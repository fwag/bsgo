package checker_test

import (
	"context"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/scheduler/buildrepo"
	"github.com/openSUSE/bsgo/pkg/scheduler/checker"
	"github.com/openSUSE/bsgo/pkg/storage"
)

// setRebuild changes the rebuild policy of the test target.
func (w *world) setRebuild(policy string) {
	w.t.Helper()
	tgt := w.prj.Targets[testRepo]
	tgt.Flags.Rebuild = policy
	w.prj.Targets[testRepo] = tgt
	w.saveProject()
}

// fail emulates a failed job: the unit's binaries stay as they were and the
// status consumer records the failure.
func (w *world) fail(job *checker.JobSpec, details string) {
	w.t.Helper()
	pkg, flavor := buildrepo.SplitUnit(job.Package)
	err := w.store.UpsertBuildState(context.Background(), &storage.PackageBuildState{
		Project: job.Project, Repo: job.Repo, Arch: job.Arch, Package: pkg, Flavor: flavor,
		State: storage.StateFailed, Details: details, SourceCommit: job.SourceCommit, Meta: job.Meta, JobID: job.JobID,
	})
	if err != nil {
		w.t.Fatal(err)
	}
}

// localLibApp builds lib and app (app requires lib) under the given policy.
func localLibApp(t *testing.T, policy string) *world {
	t.Helper()
	w := newWorld(t, nil)
	w.setRebuild(policy)
	w.pkg("lib", nil)
	w.pkg("app", []string{"lib"})
	w.run()
	w.finish(w.wantJobs("lib")[0], binary("lib", "1"))
	w.run()
	w.finish(w.wantJobs("app")[0], binary("app", "1"))
	w.run()
	w.wantJobs()
	return w
}

func (w *world) touchLib() {
	w.addPackage("lib", map[string]string{"lib.spec": spec("lib", nil) + "# changed\n"})
}

func (w *world) wantBuilt(unit string, meta string) {
	w.t.Helper()
	if got := w.state(unit).BuiltMeta; got != meta {
		w.t.Errorf("%s built_meta %q, want %q", unit, got, meta)
	}
}

func TestLocalSwitchFromTransitiveSchedulesNothing(t *testing.T) {
	w := localLibApp(t, "transitive")
	libMeta, appMeta := w.state("lib").BuiltMeta, w.state("app").BuiltMeta
	w.setRebuild("local")
	w.run()
	w.wantJobs()
	w.wantState("lib", storage.StateSucceeded, "")
	w.wantState("app", storage.StateSucceeded, "")
	w.wantBuilt("lib", libMeta)
	w.wantBuilt("app", appMeta)
	if st := w.state("app"); st.Meta != appMeta {
		t.Errorf("app meta %q, want it unchanged %q", st.Meta, appMeta)
	}
}

func TestLocalSourceChangeRecordsTheFullMeta(t *testing.T) {
	w := localLibApp(t, "local")
	commit := w.addPackage("app", map[string]string{"app.spec": spec("app", []string{"lib"}) + "# changed\n"})
	w.run()
	jobs := w.wantJobs("app")
	if jobs[0].Explain != "source change" {
		t.Errorf("explain %q, want source change", jobs[0].Explain)
	}
	metas, err := w.store.GetBuildMetas(context.Background(), testProject, testRepo, testArch, []string{jobs[0].Meta})
	if err != nil || len(metas) != 1 {
		t.Fatalf("meta tree of the job: %v %v", metas, err)
	}
	lines := metas[0].Lines
	if len(lines) < 2 || lines[0] != commit+"  app" || !strings.HasSuffix(lines[1], "  lib") {
		t.Errorf("meta lines %q, want the commit of app and a line for lib", lines)
	}
	w.finish(jobs[0], binary("app", "2"))
	w.wantBuilt("app", jobs[0].Meta)
	w.run()
	w.wantJobs()
}

func TestLocalIgnoresDependencyRebuild(t *testing.T) {
	w := localLibApp(t, "local")
	w.touchLib()
	w.run()
	w.finish(w.wantJobs("lib")[0], binary("lib", "2"))
	w.run()
	w.wantJobs()
	w.wantState("app", storage.StateSucceeded, "")
}

func TestLocalFailedUnitStaysFailed(t *testing.T) {
	w := newWorld(t, nil)
	w.setRebuild("local")
	w.pkg("p", nil)
	w.run()
	first := w.wantJobs("p")[0]
	w.fail(first, "build failed")
	w.run()
	w.wantJobs()
	w.wantState("p", storage.StateFailed, "build failed")

	w.force("p")
	w.run()
	second := w.wantJobs("p")[0]
	if second.Explain != "forced rebuild" || second.BCnt != first.BCnt+1 {
		t.Errorf("forced job %q B_CNT %d, want forced rebuild and %d", second.Explain, second.BCnt, first.BCnt+1)
	}
	w.fail(second, "build failed again")

	w.touch("p", nil)
	w.run()
	if got := w.wantJobs("p")[0].Explain; got != "source change" {
		t.Errorf("explain %q, want source change", got)
	}
}

func TestLocalFailedRebuildOfBuiltSourceStaysFailed(t *testing.T) {
	w := newWorld(t, nil)
	w.setRebuild("local")
	w.pkg("p", nil)
	w.run()
	w.finish(w.wantJobs("p")[0], binary("p", "1"))
	w.touch("p", nil)
	w.run()
	w.fail(w.wantJobs("p")[0], "boom")
	w.run()
	w.wantJobs()
	w.wantState("p", storage.StateFailed, "boom")
}

func TestLocalBlockedMatrix(t *testing.T) {
	tests := []struct {
		name      string
		setup     func(w *world)
		wantState string
	}{
		{"succeeded build of the source", func(w *world) {}, storage.StateSucceeded},
		{"failed build of the source", func(w *world) {
			w.force("app")
			w.run()
			w.fail(w.wantJobs("app")[0], "boom")
		}, storage.StateFailed},
		{"source change", func(w *world) {
			w.touch("app", []string{"lib"})
		}, storage.StateBlocked},
		{"never built", func(w *world) {
			w.pkg("other", []string{"lib"})
		}, storage.StateBlocked},
		{"forced", func(w *world) { w.force("app") }, storage.StateBlocked},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := localLibApp(t, "local")
			tc.setup(w)
			w.touchLib()
			w.run()
			w.wantJobs("lib")
			unit := "app"
			if tc.name == "never built" {
				unit = "other"
			}
			if got := w.state(unit).State; got != tc.wantState {
				t.Errorf("%s: state %s, want %s", unit, got, tc.wantState)
			}
		})
	}
}

func TestLocalSwitchBackRebuildsOnlyStaleUnits(t *testing.T) {
	w := localLibApp(t, "local")
	w.touchLib()
	w.run()
	w.finish(w.wantJobs("lib")[0], binary("lib", "2"))
	w.run()
	w.wantJobs()

	w.setRebuild("transitive")
	w.run()
	jobs := w.wantJobs("app")
	if jobs[0].Explain != "meta change" {
		t.Errorf("explain %q, want meta change", jobs[0].Explain)
	}
	w.finish(jobs[0], binary("app", "2"))
	w.run()
	w.wantJobs()
}

func TestLocalSwitchBackWithoutChangesSchedulesNothing(t *testing.T) {
	w := localLibApp(t, "local")
	w.setRebuild("transitive")
	w.run()
	w.wantJobs()
}

func TestLocalCycleSourceChangeBuildsOnlyThatMember(t *testing.T) {
	w := abcWorld(t)
	w.setRebuild("local")
	w.rounds(10)
	w.touch("a", []string{"b", "c"})
	if got := joinRounds(w.rounds(10)); got != "a:source change" {
		t.Errorf("rounds %q, want only a", got)
	}
}

func TestLocalMultibuild(t *testing.T) {
	w := newWorld(t, nil)
	w.setRebuild("local")
	files := func(extra string) map[string]string {
		return map[string]string{
			"m.spec":      spec("m", nil) + extra,
			"_multibuild": "<multibuild><flavor>mini</flavor></multibuild>",
		}
	}
	w.addPackage("m", files(""))
	w.run()
	jobs := w.wantJobs("m", "m:mini")
	w.finish(jobs[0], binary("m", "1"))
	w.fail(jobs[1], "flavor broke")
	w.run()
	w.wantJobs()
	w.wantState("m", storage.StateSucceeded, "")
	w.wantState("m:mini", storage.StateFailed, "flavor broke")

	w.addPackage("m", files("# changed\n"))
	w.run()
	for _, j := range w.wantJobs("m", "m:mini") {
		if j.Explain != "source change" {
			t.Errorf("%s explain %q, want source change", j.Package, j.Explain)
		}
	}
}

func TestLocalDoneUnitsAllocateNoCounters(t *testing.T) {
	w := localLibApp(t, "local")
	before := w.state("app")
	for range 3 {
		w.run()
		w.wantJobs()
	}
	after := w.state("app")
	if after.Bcnt != before.Bcnt || after.Versrel != before.Versrel {
		t.Errorf("counters %d %q, want %d %q", after.Bcnt, after.Versrel, before.Bcnt, before.Versrel)
	}
}

func TestLocalKeepsInFlightJobOfTheCurrentSource(t *testing.T) {
	w := newWorld(t, nil)
	w.setRebuild("local")
	w.pkg("p", nil)
	w.run()
	first := w.wantJobs("p")[0]
	w.run()
	w.wantJobs()
	w.wantState("p", storage.StateScheduled, "new build")
	if got := w.state("p").JobID; got != first.JobID {
		t.Errorf("job ID %s, want %s", got, first.JobID)
	}
}
