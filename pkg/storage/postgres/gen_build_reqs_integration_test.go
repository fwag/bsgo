package postgres_test

import (
	"context"
	"slices"
	"testing"

	"github.com/openSUSE/bsgo/pkg/storage"
)

func TestPostgresGenBuildReqs(t *testing.T) {
	store, prj := newCheckerStore(t)
	ctx := context.Background()
	g := &storage.GenBuildReqs{
		Project: prj, Repo: "std", Arch: "x86_64", Package: "gnome-calculator",
		SourceCommit: "c1", Digest: "d1", Requires: []string{"a", "(b or c)"},
	}
	if err := store.SetGenBuildReqs(ctx, g); err != nil {
		t.Fatal(err)
	}
	// A newer generation replaces the earlier one; an empty list is kept.
	g2 := *g
	g2.SourceCommit, g2.Digest, g2.Requires = "c2", "d2", nil
	if err := store.SetGenBuildReqs(ctx, &g2); err != nil {
		t.Fatal(err)
	}
	got, err := store.ListGenBuildReqs(ctx, prj, "std", "x86_64")
	if err != nil || len(got) != 1 || got[0].Digest != "d2" || got[0].SourceCommit != "c2" || len(got[0].Requires) != 0 {
		t.Fatalf("got %+v, %v: want the replacement", got, err)
	}
	g3 := *g
	g3.Flavor, g3.Requires = "mini", []string{"x"}
	if err := store.SetGenBuildReqs(ctx, &g3); err != nil {
		t.Fatal(err)
	}
	got, _ = store.ListGenBuildReqs(ctx, prj, "std", "x86_64")
	if len(got) != 2 || got[1].Flavor != "mini" || !slices.Equal(got[1].Requires, []string{"x"}) {
		t.Errorf("flavors are separate units: %+v", got)
	}
	if other, err := store.ListGenBuildReqs(ctx, prj, "std", "i586"); err != nil || len(other) != 0 {
		t.Errorf("another arch sees %+v, %v", other, err)
	}
}
