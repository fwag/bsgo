package checker_test

import (
	"context"
	"testing"

	"github.com/openSUSE/bsgo/pkg/scheduler/checker"
	"github.com/openSUSE/bsgo/pkg/storage"
)

// setJobState writes the row a job status message makes.
func (w *world) setJobState(unit, jobID, state string) {
	w.t.Helper()
	st := *w.state(unit)
	st.State, st.JobID = state, jobID
	if err := w.store.UpsertBuildState(context.Background(), &st); err != nil {
		w.t.Fatal(err)
	}
}

// snapshotStore hands out the build states as they were, then lets a hook
// change the store: the pass keeps working on the stale snapshot.
type snapshotStore struct {
	*storage.MemoryStore
	after func()
}

func (s *snapshotStore) ListBuildStates(ctx context.Context, project string, f storage.BuildStateFilter) ([]*storage.PackageBuildState, error) {
	list, err := s.MemoryStore.ListBuildStates(ctx, project, f)
	if s.after != nil {
		after := s.after
		s.after = nil
		after()
	}
	return list, err
}

// TestStatusDuringEmitIsNotOverwritten: the dispatcher starts a job inside
// Emit, and the DISPATCHING/BUILDING status lands before the pass stores its
// scheduled row. The stale scheduled row must not win.
func TestStatusDuringEmitIsNotOverwritten(t *testing.T) {
	for _, state := range []string{storage.StateDispatching, storage.StateBuilding, storage.StateSucceeded, storage.StateFailed} {
		t.Run(state, func(t *testing.T) {
			w := newWorld(t, nil)
			w.pkg("p", nil)
			w.sink.onEmit = func(j *checker.JobSpec) {
				st := &storage.PackageBuildState{
					Project: testProject, Repo: testRepo, Arch: testArch, Package: j.Package,
					State: state, JobID: j.JobID,
				}
				if err := w.store.UpsertBuildStates(context.Background(), []*storage.PackageBuildState{st}); err != nil {
					t.Fatal(err)
				}
			}
			w.run()
			if got := w.state("p").State; got != state {
				t.Errorf("state %s after the pass, want %s", got, state)
			}
		})
	}
}

// TestFinishedJobIsNotResent: a pass reads a unit as scheduled, the job
// finishes while the pass runs, and the pass must not emit the job again (the
// dispatcher forgot it, and the worker would build it a second time).
func TestFinishedJobIsNotResent(t *testing.T) {
	for _, state := range []string{storage.StateDispatching, storage.StateBuilding, storage.StateSucceeded, storage.StateFailed} {
		t.Run(state, func(t *testing.T) {
			w := newWorld(t, nil)
			w.pkg("p", nil)
			w.run()
			job := w.wantJobs("p")[0]
			ss := &snapshotStore{MemoryStore: w.store}
			ss.after = func() { w.setJobState("p", job.JobID, state) }
			w.deps.Store = ss
			w.chk = checker.New(w.deps)
			t.Cleanup(func() { w.chk.Close() })

			w.run()
			if w.sink.resent != 0 || len(w.sink.take()) != 0 {
				t.Errorf("job %s emitted again after it moved to %s", job.JobID, state)
			}
			if got := w.state("p").State; got != state {
				t.Errorf("state %s, want %s", got, state)
			}
		})
	}
}

// TestAbortedJobIsResent: a job that went back to scheduled with the same ID
// (aborted) is still emitted again.
func TestAbortedJobIsResent(t *testing.T) {
	w := newWorld(t, nil)
	w.pkg("p", nil)
	w.run()
	job := w.wantJobs("p")[0]
	w.setJobState("p", job.JobID, storage.StateScheduled)
	w.run()
	if w.sink.resent != 1 {
		t.Errorf("resent %d, want 1", w.sink.resent)
	}
}
