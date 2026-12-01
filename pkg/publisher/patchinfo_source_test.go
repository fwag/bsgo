package publisher_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/manifest"
	"github.com/openSUSE/bsgo/pkg/patchinfo"
	"github.com/openSUSE/bsgo/pkg/publisher"
	"github.com/openSUSE/bsgo/pkg/scheduler/buildrepo"
	"github.com/openSUSE/bsgo/pkg/storage"
	"github.com/openSUSE/bsgo/pkg/updateinfo"
)

func patchinfoWorld(t *testing.T) (*storage.MemoryStore, *publisher.MemoryStore) {
	t.Helper()
	st := storage.NewMemoryStore()
	ctx := context.Background()
	for _, n := range []string{"bash", "patchinfo.b", "patchinfo.a", "patchinfo.pending"} {
		pm := &manifest.PackageManifest{SchemaVersion: "v1", Package: manifest.PackageInfo{Name: n}, Source: manifest.PackageSource{Git: "g"}}
		if strings.HasPrefix(n, "patchinfo") {
			pm.Patchinfo = &manifest.Patchinfo{Tree: "t", Path: n, XML: "<patchinfo/>"}
		}
		if err := st.UpsertPackage(ctx, testPrpa.Project, pm); err != nil {
			t.Fatal(err)
		}
	}
	return st, publisher.NewMemoryStore()
}

func row(pkg, state, meta string) *storage.PackageBuildState {
	return &storage.PackageBuildState{
		Project: testPrpa.Project, Repo: testPrpa.Repo, Arch: testPrpa.Arch, Package: pkg, State: state,
		SourceCommit: "t", Meta: meta,
	}
}

func TestPatchinfoEnrichment(t *testing.T) {
	st, objs := patchinfoWorld(t)
	ctx := context.Background()
	for _, r := range []*storage.PackageBuildState{
		row("bash", storage.StateSucceeded, "m"), row("patchinfo.a", storage.StateSucceeded, "da"),
		row("patchinfo.b", storage.StateSucceeded, "db"), row("patchinfo.pending", storage.StateBlocked, ""),
	} {
		if err := st.UpsertBuildState(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"a", "b"} {
		objs.Set(buildrepo.ArtifactPrefix(testPrpa, "patchinfo."+id)+"updateinfo.xml",
			updateinfo.Marshal([]updateinfo.Update{{ID: id, Type: "security"}}))
	}
	enr, err := publisher.PatchinfoEnrichment(st, objs)(ctx, testPrpa)
	if err != nil {
		t.Fatal(err)
	}
	if len(enr.Updates) != 2 || enr.Updates[0].ID != "a" || enr.Updates[1].ID != "b" {
		t.Errorf("updates %+v, want a then b", enr.Updates)
	}
	if !reflect.DeepEqual(enr.Patchinfos, []string{"patchinfo.a", "patchinfo.b"}) {
		t.Errorf("patchinfos %v: only succeeded patchinfos count", enr.Patchinfos)
	}
	if want := patchinfo.StateDigest(map[string]string{"patchinfo.a": "da", "patchinfo.b": "db"}); enr.StateDigest != want {
		t.Errorf("digest %s, want %s", enr.StateDigest, want)
	}
}

func TestPatchinfoEnrichmentWithoutPatchinfos(t *testing.T) {
	st := storage.NewMemoryStore()
	enr, err := publisher.PatchinfoEnrichment(st, publisher.NewMemoryStore())(context.Background(), testPrpa)
	if err != nil || !enr.Empty() || enr.StateDigest != "" || len(enr.Patchinfos) != 0 {
		t.Errorf("%+v %v", enr, err)
	}
}

func TestPatchinfoEnrichmentMissingUpdateinfoFails(t *testing.T) {
	st, objs := patchinfoWorld(t)
	if err := st.UpsertBuildState(context.Background(), row("patchinfo.a", storage.StateSucceeded, "da")); err != nil {
		t.Fatal(err)
	}
	if _, err := publisher.PatchinfoEnrichment(st, objs)(context.Background(), testPrpa); err == nil {
		t.Error("a succeeded patchinfo without updateinfo.xml must fail")
	}
}
