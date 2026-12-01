package checker_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/manifest"
	"github.com/openSUSE/bsgo/pkg/patchinfo"
	"github.com/openSUSE/bsgo/pkg/scheduler/buildrepo"
	"github.com/openSUSE/bsgo/pkg/storage"
)

// fakeBuilder records the builds the checker asks for.
type fakeBuilder struct {
	reqs []patchinfo.BuildRequest
	err  error
}

func (f *fakeBuilder) Build(_ context.Context, req patchinfo.BuildRequest) (patchinfo.BuildResult, error) {
	if f.err != nil {
		return patchinfo.BuildResult{}, f.err
	}
	f.reqs = append(f.reqs, req)
	return patchinfo.BuildResult{Digest: sha("updateinfo " + req.Tree + " " + strings.Join(req.Listed, ","))}, nil
}

func (f *fakeBuilder) take() []patchinfo.BuildRequest {
	out := f.reqs
	f.reqs = nil
	return out
}

const piHead = `<patchinfo incident="7"><category>security</category><seperate_build_arch/>`

func piXML(packages ...string) string {
	var b strings.Builder
	b.WriteString(piHead)
	for _, p := range packages {
		b.WriteString("<package>" + p + "</package>")
	}
	return b.String() + "</patchinfo>"
}

func (w *world) withBuilder() *fakeBuilder {
	fb := &fakeBuilder{}
	w.deps.Patchinfo = fb
	w.restart()
	return fb
}

// addPatchinfo registers a patchinfo package and returns its tree id.
func (w *world) addPatchinfo(name, xml string, mutate ...func(*manifest.PackageManifest)) string {
	w.t.Helper()
	tree := commitOf(xml)
	pm := &manifest.PackageManifest{
		SchemaVersion: "v1",
		Package:       manifest.PackageInfo{Name: name},
		Source:        manifest.PackageSource{Git: "https://git.example/project.git"},
		Build:         manifest.PackageBuild{Enabled: true},
		Patchinfo:     &manifest.Patchinfo{Tree: tree, Path: name, XML: xml},
	}
	for _, m := range mutate {
		m(pm)
	}
	if err := w.store.UpsertPackage(context.Background(), w.prj.Project.Name, pm); err != nil {
		w.t.Fatal(err)
	}
	return tree
}

func TestPatchinfoWaitsForPackagesThenBuilds(t *testing.T) {
	w := newWorld(t, nil)
	fb := w.withBuilder()
	w.pkg("a", nil)
	tree := w.addPatchinfo("patchinfo.1", piXML("a"))

	w.run()
	jobs := w.wantJobs("a")
	w.wantState("patchinfo.1", storage.StateBlocked, "blocked: a (scheduled)")
	if got := fb.take(); len(got) != 0 {
		t.Fatalf("built while a package is scheduled: %+v", got)
	}

	w.finish(jobs[0], binary("a", "1"))
	res := w.run()
	w.wantJobs()
	reqs := fb.take()
	if len(reqs) != 1 || reqs[0].Unit != "patchinfo.1" || reqs[0].Tree != tree || strings.Join(reqs[0].Listed, ",") != "a" ||
		reqs[0].Project != testProject || reqs[0].Arch != testArch || reqs[0].Now.IsZero() {
		t.Fatalf("build requests %+v", reqs)
	}
	w.wantState("patchinfo.1", storage.StateSucceeded, "")
	st := w.state("patchinfo.1")
	if st.BuiltCommit != tree || st.SourceCommit != tree || st.BuiltMeta == "" || st.JobID != "" {
		t.Errorf("row %+v: want built_commit=source_commit=tree, the updateinfo digest as meta and no job", st)
	}
	if res.Counts[storage.StateSucceeded] != 2 || len(res.Scheduled) != 0 {
		t.Errorf("counts %v scheduled %v", res.Counts, res.Scheduled)
	}
}

func TestPatchinfoIsNotRebuiltWhenAPackageIs(t *testing.T) {
	w := newWorld(t, nil)
	fb := w.withBuilder()
	w.pkg("a", nil)
	w.addPatchinfo("patchinfo.1", piXML("a"))
	w.run()
	w.finish(w.wantJobs("a")[0], binary("a", "1"))
	w.run()
	fb.take()

	w.run()
	if len(fb.take()) != 0 {
		t.Error("an unchanged patchinfo must not be built again")
	}
	// a changes: the patchinfo stays done (rebuild local: its own source only).
	w.pkg("a", []string{"a-dep"}) // new spec, new commit
	w.pkg("a-dep", nil)
	w.run()
	w.wantState("patchinfo.1", storage.StateSucceeded, "")
	if len(fb.take()) != 0 {
		t.Error("a rebuilt listed package must not rebuild the patchinfo")
	}
}

func TestPatchinfoSourceChangeBuildsAgain(t *testing.T) {
	w := newWorld(t, nil)
	fb := w.withBuilder()
	w.pkg("a", nil)
	w.addPatchinfo("patchinfo.1", piXML("a"))
	w.run()
	w.finish(w.wantJobs("a")[0], binary("a", "1"))
	w.run()
	fb.take()
	first := w.state("patchinfo.1").BuiltMeta

	tree := w.addPatchinfo("patchinfo.1", strings.Replace(piXML("a"), `incident="7"`, `incident="8"`, 1))
	w.run()
	reqs := fb.take()
	if len(reqs) != 1 || reqs[0].Tree != tree {
		t.Fatalf("requests %+v", reqs)
	}
	if st := w.state("patchinfo.1"); st.BuiltCommit != tree || st.BuiltMeta == first {
		t.Errorf("row %+v", st)
	}
}

func TestPatchinfoForcedRebuildIsConsumed(t *testing.T) {
	w := newWorld(t, nil)
	fb := w.withBuilder()
	w.pkg("a", nil)
	w.addPatchinfo("patchinfo.1", piXML("a"))
	w.run()
	w.finish(w.wantJobs("a")[0], binary("a", "1"))
	w.run()
	fb.take()

	err := w.store.RequestForcedRebuild(context.Background(), storage.ForcedRebuild{Project: testProject, Package: "patchinfo.1"})
	if err != nil {
		t.Fatal(err)
	}
	w.run()
	if len(fb.take()) != 1 {
		t.Error("a forced patchinfo must be built")
	}
	w.run()
	if len(fb.take()) != 0 {
		t.Error("the force request must be consumed")
	}
}

func TestPatchinfoStates(t *testing.T) {
	tests := []struct {
		name    string
		xml     string
		setup   func(*world)
		mutate  func(*manifest.PackageManifest)
		cfg     *manifest.ProjectConfig
		state   string
		details string
	}{
		{name: "failed package blocks", xml: piXML("a"), state: storage.StateBlocked, details: "blocked: a (failed)",
			setup: func(w *world) {
				w.pkg("a", nil)
				w.run()
				w.wantJobs("a")
				fail(w, "a")
			}},
		{name: "excluded packages only", xml: piXML("a"), state: storage.StateExcluded, details: "no package enabled",
			setup: func(w *world) {
				w.addPackage("a", map[string]string{"a.spec": "ExclusiveArch: aarch64\n" + spec("a", nil)})
			}},
		{name: "missing package", xml: piXML("a", "gone"), state: storage.StateBroken, details: "missing packages: gone",
			setup: func(w *world) { w.pkg("a", nil) }},
		{name: "missing flavor", xml: piXML("a:nope"), state: storage.StateBroken, details: "missing packages: a:nope",
			setup: func(w *world) { w.pkg("a", nil) }},
		{name: "bad xml", xml: "<patchinfo><bogus/></patchinfo>", state: storage.StateBroken,
			details: "bad patchinfo: _patchinfo: unknown element <bogus>", setup: func(w *world) { w.pkg("a", nil) }},
		{name: "onlybuild whitelist", xml: piXML("a"), cfg: &manifest.ProjectConfig{BuildFlags: []string{"onlybuild:a"}},
			state: storage.StateExcluded, details: "package whitelist", setup: func(w *world) { w.pkg("a", nil) }},
		{name: "disabled", xml: piXML("a"), mutate: func(m *manifest.PackageManifest) { m.Build.Enabled = false },
			state: storage.StateDisabled, setup: func(w *world) { w.pkg("a", nil) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t, nil, func(w *world) { w.prj.PublicConfig = tc.cfg })
			fb := w.withBuilder()
			tc.setup(w)
			var mut []func(*manifest.PackageManifest)
			if tc.mutate != nil {
				mut = append(mut, tc.mutate)
			}
			w.addPatchinfo("patchinfo.1", tc.xml, mut...)
			w.run()
			w.wantState("patchinfo.1", tc.state, tc.details)
			if len(fb.take()) != 0 {
				t.Error("must not build")
			}
		})
	}
}

func fail(w *world, unit string) {
	w.t.Helper()
	err := w.store.UpsertBuildState(context.Background(), &storage.PackageBuildState{
		Project: testProject, Repo: testRepo, Arch: testArch, Package: unit, State: storage.StateFailed, Details: "boom",
	})
	if err != nil {
		w.t.Fatal(err)
	}
}

func TestPatchinfoWithoutBuilderStaysBlocked(t *testing.T) {
	w := newWorld(t, nil)
	w.pkg("a", nil)
	w.addPatchinfo("patchinfo.1", piXML("a"))
	w.run()
	w.finish(w.wantJobs("a")[0], binary("a", "1"))
	res := w.run()
	w.wantState("patchinfo.1", storage.StateBlocked, "patchinfo build failed: no patchinfo builder configured")
	if res.RetryAfter == 0 {
		t.Error("a failed build must ask for another pass")
	}
}

func TestPatchinfoBuilderErrorIsRetried(t *testing.T) {
	w := newWorld(t, nil)
	fb := w.withBuilder()
	w.pkg("a", nil)
	w.addPatchinfo("patchinfo.1", piXML("a"))
	w.run()
	w.finish(w.wantJobs("a")[0], binary("a", "1"))
	fb.err = errors.New("s3 down")
	res := w.run()
	w.wantState("patchinfo.1", storage.StateBlocked, "patchinfo build failed: s3 down")
	if res.RetryAfter == 0 {
		t.Error("want a retry")
	}
	fb.err = nil
	w.run()
	w.wantState("patchinfo.1", storage.StateSucceeded, "")
	if len(fb.take()) != 1 {
		t.Error("the retry must build")
	}
}

func TestPatchinfoJoinsTheRepositoryStateHash(t *testing.T) {
	w := newWorld(t, nil)
	fb := w.withBuilder()
	w.pkg("a", nil)
	w.addPatchinfo("patchinfo.1", piXML("a"))
	w.run()
	w.finish(w.wantJobs("a")[0], binary("a", "1"))
	w.run()
	fb.take()
	idx, err := w.indexes.Index(context.Background(), w.prpa)
	if err != nil {
		t.Fatal(err)
	}
	digest := patchinfo.StateDigest(map[string]string{"patchinfo.1": w.state("patchinfo.1").BuiltMeta})
	st, err := w.store.GetPrpaState(context.Background(), testProject, testRepo, testArch)
	if err != nil {
		t.Fatal(err)
	}
	if want := buildrepo.StateHash(idx.Hash, digest); st.IndexHash != want || want == idx.Hash {
		t.Errorf("repository state hash %s, want %s (index %s)", st.IndexHash, want, idx.Hash)
	}
}

func TestPatchinfoNeverEntersTheBuildRepository(t *testing.T) {
	w := newWorld(t, nil)
	w.withBuilder()
	w.pkg("a", nil)
	w.addPatchinfo("patchinfo.1", piXML("a"))
	w.pkg("b", []string{"patchinfo.1"}) // nothing provides this: patchinfos produce no binaries
	w.run()
	w.finish(w.wantJobs("a")[0], binary("a", "1"))
	w.run()
	w.wantState("patchinfo.1", storage.StateSucceeded, "")
	if st := w.state("b"); st.State != storage.StateUnresolvable {
		t.Errorf("b is %s, a patchinfo must not provide anything", st.State)
	}
}
