package indexer_test

import (
	"context"
	"slices"
	"testing"

	"github.com/openSUSE/bsgo/pkg/bininfo"
	"github.com/openSUSE/bsgo/pkg/scheduler/buildrepo"
	"github.com/openSUSE/bsgo/pkg/scheduler/indexer"
	"github.com/openSUSE/bsgo/pkg/solv"
)

func solvSemantics(t *testing.T, blob []byte) (provs, reqs []string) {
	t.Helper()
	pool, err := solv.NewPool("x86_64")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.LoadRepoFromMemory("idx", blob); err != nil {
		t.Fatal(err)
	}
	return pool.AllProvides(), pool.AllRequires()
}

func TestRebuildMatchesIncrementalIndex(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	app := rpm("app", "1")
	app.Requires = []bininfo.Dep{{Name: "lib-feature"}}
	for _, step := range []struct {
		unit string
		bins []bininfo.BinInfo
	}{
		{"lib", []bininfo.BinInfo{rpm("lib", "1")}},
		{"app", []bininfo.BinInfo{app}},
		{"lib:flavor", []bininfo.BinInfo{rpm("libflavor", "1")}},
		{"lib", []bininfo.BinInfo{rpm("lib", "2"), rpm("lib-devel", "2")}},
	} {
		if _, err := e.integrate(step.unit, e.upload(step.unit, step.bins...)); err != nil {
			t.Fatal(err)
		}
	}
	inc, err := e.ix.Reader.Index(ctx, e.prpa)
	if err != nil {
		t.Fatal(err)
	}
	units := indexer.UnitsFromKeys(e.prpa, e.blobs.Keys())
	if want := []string{"app", "lib", "lib:flavor"}; !slices.Equal(units, want) {
		t.Fatalf("units %v, want %v", units, want)
	}

	before := len(e.blobs.Keys())
	dry, err := e.ix.Rebuild(ctx, e.prpa, units, true)
	if err != nil || dry.Changed != (dry.OldHash != dry.NewHash) || !dry.DryRun || dry.Binaries != len(inc.Entries) || len(e.blobs.Keys()) != before {
		t.Fatalf("dry run: %+v, %v (objects %d -> %d)", dry, err, before, len(e.blobs.Keys()))
	}
	res, err := e.ix.Rebuild(ctx, e.prpa, units, false)
	if err != nil {
		t.Fatal(err)
	}
	full, err := e.ix.Reader.Index(ctx, e.prpa)
	if err != nil || full.Hash != res.NewHash || res.OldHash != inc.Hash {
		t.Fatalf("pointer not moved to the rebuilt index: %+v, %v", res, err)
	}
	ip, ir := solvSemantics(t, inc.Solv)
	fp, fr := solvSemantics(t, full.Solv)
	if !slices.Equal(ip, fp) || !slices.Equal(ir, fr) {
		t.Errorf("rebuilt index differs from the incremental one:\n%v\n%v\n%v\n%v", ip, fp, ir, fr)
	}
	ie, err := buildrepo.EncodeEntries(inc.Entries)
	if err != nil {
		t.Fatal(err)
	}
	fe, err := buildrepo.EncodeEntries(full.Entries)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ie, fe) {
		t.Errorf("entries differ: %v vs %v", inc.Entries, full.Entries)
	}
	if _, err := e.ix.Rebuild(ctx, e.prpa, []string{"missing"}, true); err == nil {
		t.Error("a unit without bininfo.json must fail the rebuild")
	}
}

func TestRebuildKeepsImportUnits(t *testing.T) {
	ctx := context.Background()
	e := newExportEnv(t)
	i686 := rpmArch("glibc", "2.40", "i686")
	lib32 := rpmArch("glibc-32bit", "2.40", "x86_64")
	lib32.Requires = []bininfo.Dep{{Name: "glibc-feature"}}
	if _, err := e.integrate("glibc", e.upload("glibc", i686, lib32)); err != nil {
		t.Fatal(err)
	}
	x86 := buildrepo.Prpa{Project: e.prpa.Project, Repo: e.prpa.Repo, Arch: "x86_64"}
	native := e.prpa
	e.prpa = x86
	if _, err := e.integrate("app", e.upload("app", rpm("app", "1"))); err != nil {
		t.Fatal(err)
	}
	e.prpa = native
	cur, err := e.ix.Reader.Index(ctx, x86)
	if err != nil || len(cur.Entries) != 2 {
		t.Fatalf("setup: %d entries, %v", len(cur.Entries), err)
	}
	dry, err := e.ix.Rebuild(ctx, x86, []string{"app"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"glibc:import:i586"}; !slices.Equal(dry.KeptUnits, want) || dry.Units != 2 || dry.Binaries != 2 || dry.Changed != (dry.OldHash != dry.NewHash) {
		t.Fatalf("dry run %+v, want kept %v, 2 units, 2 binaries, changed iff the hash differs", dry, want)
	}
	res, err := e.ix.Rebuild(ctx, x86, []string{"app"}, false)
	if err != nil {
		t.Fatalf("rebuild %+v, %v", res, err)
	}
	full, err := e.ix.Reader.Index(ctx, x86)
	if err != nil {
		t.Fatal(err)
	}
	ie, _ := buildrepo.EncodeEntries(cur.Entries)
	fe, _ := buildrepo.EncodeEntries(full.Entries)
	if !slices.Equal(ie, fe) {
		t.Errorf("entries changed: %v vs %v", cur.Entries, full.Entries)
	}
	_, reqs := solvSemantics(t, full.Solv)
	if !slices.Contains(reqs, "glibc-32bit: glibc-feature") {
		t.Errorf("dependency data of the kept unit is lost: %v", reqs)
	}
}

func TestRebuildDryRunReportsChange(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	if _, err := e.integrate("a", e.upload("a", rpm("a", "1"))); err != nil {
		t.Fatal(err)
	}
	e.upload("b", rpm("b", "1"))
	dry, err := e.ix.Rebuild(ctx, e.prpa, []string{"a", "b"}, true)
	if err != nil || !dry.Changed || !dry.DryRun || dry.OldHash == dry.NewHash {
		t.Fatalf("dry run %+v, %v: a new unit must report changed", dry, err)
	}
}

func TestRebuildMapsFlavorDirectoriesToUnits(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	// The worker uploads a flavored unit "a:f" into the directory "a:f:f".
	if _, err := e.integrate("a:f", e.upload("a:f:f", rpm("a", "1"))); err != nil {
		t.Fatal(err)
	}
	cur, err := e.ix.Reader.Index(ctx, e.prpa)
	if err != nil {
		t.Fatal(err)
	}
	dirs := indexer.UnitsFromKeys(e.prpa, e.blobs.Keys())
	dry, err := e.ix.Rebuild(ctx, e.prpa, dirs, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(dry.KeptUnits) != 0 || dry.Units != 1 || dry.Binaries != len(cur.Entries) {
		t.Fatalf("dry run %+v: the flavor directory must map to the unit a:f, not be kept besides it", dry)
	}
	if _, err := e.ix.Rebuild(ctx, e.prpa, dirs, false); err != nil {
		t.Fatal(err)
	}
	full, _ := e.ix.Reader.Index(ctx, e.prpa)
	ie, _ := buildrepo.EncodeEntries(cur.Entries)
	fe, _ := buildrepo.EncodeEntries(full.Entries)
	if !slices.Equal(ie, fe) {
		t.Errorf("entries changed: %v vs %v", cur.Entries, full.Entries)
	}
}
