package checker_test

import (
	"context"
	"testing"

	"github.com/openSUSE/bsgo/pkg/bininfo"
	"github.com/openSUSE/bsgo/pkg/manifest"
	"github.com/openSUSE/bsgo/pkg/scheduler/checker"
	"github.com/openSUSE/bsgo/pkg/scheduler/coord"
	"github.com/openSUSE/bsgo/pkg/storage"
)

// withDependencyArchs restricts the bootstrap dependency to archs and makes
// the target build for x86_64 and i586.
func withDependencyArchs(archs ...string) worldOpt {
	return func(w *world) {
		tgt := w.prj.Targets[testRepo]
		tgt.Architectures = []string{"x86_64", "i586"}
		tgt.Dependencies[0].Archs = archs
		w.prj.Targets[testRepo] = tgt
	}
}

func bootBinary(name, arch string) bininfo.BinInfo {
	b := binary(name, "0")
	b.Arch = arch
	b.Filename = name + "-0-1." + arch + ".rpm"
	return b
}

func TestDependencyArchsExcludeBootstrapFromOtherArch(t *testing.T) {
	boot := []bininfo.BinInfo{bootBinary("lib", "x86_64"), bootBinary("lib", "i586")}
	w := newWorld(t, boot, withDependencyArchs("i586"))
	w.pkg("app", []string{"lib"})
	w.run()
	w.wantJobs()
	if st := w.state("app"); st.State == storage.StateScheduled {
		t.Errorf("app scheduled on x86_64 without the bootstrap dependency: %+v", st)
	}
	if n := w.deps.DoD.(*fakeDoD).calls.Load(); n != 0 {
		t.Errorf("%d DoD calls for a skipped element, want 0", n)
	}
}

func TestDependencyArchsKeepBootstrapOnListedArch(t *testing.T) {
	boot := []bininfo.BinInfo{bootBinary("lib", "x86_64"), bootBinary("lib", "i586")}
	w := newWorld(t, boot, withDependencyArchs("i586"), func(w *world) { w.prpa.Arch = "i586" })
	w.pkg("app", []string{"lib"})
	w.run()
	job := w.wantJobs("app")[0]
	if len(job.Bdeps) != 1 || job.Bdeps[0].Source.URL != bootURL+"i586/lib-0-1.i586.rpm" {
		t.Fatalf("bdeps %+v, want lib from the bootstrap URL", job.Bdeps)
	}
}

// Listing every architecture of the target, or none, yields the same pool and
// therefore the same job meta as before archs existed.
func TestDependencyArchsCoveringTheArchChangeNothing(t *testing.T) {
	boot := []bininfo.BinInfo{bootBinary("lib", "x86_64"), bootBinary("lib", "i586")}
	var metas, urls []string
	for _, archs := range [][]string{nil, {}, {"x86_64"}, {"x86_64", "i586"}} {
		w := newWorld(t, boot, withDependencyArchs(archs...))
		w.pkg("app", []string{"lib"})
		w.run()
		job := w.wantJobs("app")[0]
		metas = append(metas, job.Meta)
		urls = append(urls, job.Bdeps[0].Source.URL)
	}
	for i := range metas {
		if metas[i] != metas[0] || urls[i] != urls[0] {
			t.Errorf("case %d: meta %s url %s, want meta %s url %s", i, metas[i], urls[i], metas[0], urls[0])
		}
	}
}

func TestDependencyArchsLocalKeepsSucceededUnits(t *testing.T) {
	boot := []bininfo.BinInfo{bootBinary("other", "x86_64")}
	w := newWorld(t, boot, withDependencyArchs())
	w.setRebuild("local")
	w.pkg("lib", nil)
	w.pkg("app", []string{"lib"})
	w.run()
	w.finish(w.wantJobs("lib")[0], binary("lib", "1"))
	w.run()
	w.finish(w.wantJobs("app")[0], binary("app", "1"))
	w.run()
	w.wantJobs()

	tgt := w.prj.Targets[testRepo]
	tgt.Dependencies[0].Archs = []string{"i586"}
	w.prj.Targets[testRepo] = tgt
	w.saveProject()
	w.run()
	w.wantJobs()
	w.wantState("lib", storage.StateSucceeded, "")
	w.wantState("app", storage.StateSucceeded, "")
}

func TestEventsDependentsRespectArchs(t *testing.T) {
	ctx := context.Background()
	store := storage.NewMemoryStore()
	both := []string{"x86_64", "aarch64"}
	for _, prj := range []*manifest.ProjectManifest{
		{SchemaVersion: "v1", Project: manifest.ProjectInfo{Name: "base"},
			Targets: map[string]manifest.BuildTarget{"standard": {Architectures: both}}},
		{SchemaVersion: "v1", Project: manifest.ProjectInfo{Name: "arched"},
			Targets: map[string]manifest.BuildTarget{"standard": {Architectures: both, Dependencies: []manifest.DependencySource{
				{Project: "base", Target: "standard", Archs: []string{"aarch64"}}}}}},
	} {
		if err := store.UpsertProject(ctx, prj); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct{ arch, want string }{
		{"x86_64", "base/standard/x86_64"},
		{"aarch64", "arched/standard/aarch64 base/standard/aarch64"},
	}
	for _, tt := range tests {
		c := &coord.Memory{}
		e := &checker.Events{Projects: store, Marker: c}
		if err := e.BinariesIntegrated(ctx, checker.Prpa{Project: "base", Repo: "standard", Arch: tt.arch}); err != nil {
			t.Fatal(err)
		}
		if got := dirty(t, c); got != tt.want {
			t.Errorf("%s: dirty %q, want %q", tt.arch, got, tt.want)
		}
	}
}
