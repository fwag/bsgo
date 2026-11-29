package checker_test

import (
	"context"
	"slices"
	"testing"

	"github.com/openSUSE/bsgo/pkg/scheduler/checker"
	"github.com/openSUSE/bsgo/pkg/storage"
)

// dynSpec is a recipe that generates build requires.
func dynSpec(name string, requires []string) string {
	return spec(name, requires) + "%generate_buildrequires\necho extra\n"
}

// generated emulates the status consumer after a GENBUILDREQS result of job.
func (w *world) generated(job *checker.JobSpec, commit, digest string, requires ...string) {
	w.t.Helper()
	ctx := context.Background()
	err := w.store.SetGenBuildReqs(ctx, &storage.GenBuildReqs{
		Project: job.Project, Repo: job.Repo, Arch: job.Arch, Package: job.BasePackage, Flavor: job.Flavor,
		SourceCommit: commit, Digest: digest, Requires: requires,
	})
	if err != nil {
		w.t.Fatal(err)
	}
	err = w.store.UpsertBuildState(ctx, &storage.PackageBuildState{
		Project: job.Project, Repo: job.Repo, Arch: job.Arch, Package: job.BasePackage, Flavor: job.Flavor,
		State: storage.StateBlocked, Details: storage.DetailsGenBuildReqs, JobID: job.JobID,
	})
	if err != nil {
		w.t.Fatal(err)
	}
}

func bdepNames(job *checker.JobSpec) []string {
	var out []string
	for _, b := range job.Bdeps {
		out = append(out, b.Name)
	}
	return out
}

func TestGenBuildReqsAreBuildDependenciesOfTheNextJob(t *testing.T) {
	w := newWorld(t, nil)
	w.setRebuild("local")
	w.pkg("extra", nil)
	w.run()
	w.finish(w.wantJobs("extra")[0], binary("extra", "1"))
	commit := w.addPackage("app", map[string]string{"app.spec": dynSpec("app", nil)})
	w.run()
	first := w.wantJobs("app")[0]
	if first.GenBuildReqs != "" || slices.Contains(bdepNames(first), "extra") {
		t.Fatalf("the first job has no generated requires: %q %v", first.GenBuildReqs, bdepNames(first))
	}

	// The worker found "extra" and reports it.
	w.generated(first, commit, "d1", "extra")
	w.run()
	second := w.wantJobs("app")[0]
	if second.JobID == first.JobID {
		t.Error("the job with generated requires needs a job ID of its own")
	}
	if second.GenBuildReqs != "d1" || !slices.Contains(bdepNames(second), "extra") {
		t.Errorf("second job: digest %q bdeps %v, want d1 and extra", second.GenBuildReqs, bdepNames(second))
	}
	if second.Explain != "generated build requires" {
		t.Errorf("explain %q", second.Explain)
	}
	if second.CICnt != first.CICnt {
		t.Errorf("CI_CNT %d, want %d: the source did not change", second.CICnt, first.CICnt)
	}
	w.wantState("app", storage.StateScheduled, "generated build requires")

	// Passes while the job runs keep it.
	w.run()
	w.wantJobs()
	w.finish(second, binary("app", "1"))
	w.run()
	w.wantJobs()
	w.wantState("app", storage.StateSucceeded, "")
}

func TestGenBuildReqsOfAnotherCommitDoNotApply(t *testing.T) {
	w := newWorld(t, nil)
	w.setRebuild("local")
	w.pkg("extra", nil)
	w.run()
	w.finish(w.wantJobs("extra")[0], binary("extra", "1"))
	w.addPackage("app", map[string]string{"app.spec": dynSpec("app", nil)})
	w.run()
	first := w.wantJobs("app")[0]
	w.generated(first, "an-older-commit", "d1", "extra")
	w.run()
	// Without them the job is the first one again, which the sink knows.
	for _, job := range w.sink.take() {
		t.Errorf("job %s with %q %v: requires of another commit were used", job.Package, job.GenBuildReqs, bdepNames(job))
	}
	w.wantState("app", storage.StateScheduled, "generated build requires")
}

func TestGenBuildReqsRebuildABuiltSource(t *testing.T) {
	w := newWorld(t, nil)
	w.setRebuild("local")
	w.pkg("extra", nil)
	w.run()
	w.finish(w.wantJobs("extra")[0], binary("extra", "1"))
	commit := w.addPackage("app", map[string]string{"app.spec": dynSpec("app", nil)})
	w.run()
	w.finish(w.wantJobs("app")[0], binary("app", "1"))
	w.run()
	w.wantJobs()

	// A forced rebuild of the built source finds requires: it must not be
	// taken for the finished build of the same source.
	w.force("app")
	w.run()
	forced := w.wantJobs("app")[0]
	w.generated(forced, commit, "d1", "extra")
	w.run()
	again := w.wantJobs("app")[0]
	if again.GenBuildReqs != "d1" || again.Explain != "generated build requires" {
		t.Errorf("job %q explain %q, want the requires to be built with", again.GenBuildReqs, again.Explain)
	}
}

func TestGenBuildReqsWaitForTheirProducer(t *testing.T) {
	w := newWorld(t, nil)
	w.setRebuild("local")
	w.pkg("extra", nil)
	commit := w.addPackage("app", map[string]string{"app.spec": dynSpec("app", nil)})
	res := w.run()
	jobs := w.sink.take()
	if len(jobs) != 2 {
		t.Fatalf("jobs %v, result %+v", jobs, res)
	}
	for _, j := range jobs {
		if j.Package == "app" {
			w.generated(j, commit, "d1", "extra")
		}
	}
	w.run()
	w.wantJobs()
	st := w.state("app")
	if st.State != storage.StateBlocked || st.Details == storage.DetailsGenBuildReqs {
		t.Errorf("app is %s %q, want blocked on extra", st.State, st.Details)
	}
}
