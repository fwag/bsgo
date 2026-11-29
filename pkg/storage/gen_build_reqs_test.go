package storage

import (
	"context"
	"slices"
	"testing"
)

func TestMemoryGenBuildReqs(t *testing.T) {
	s := NewMemoryStore()
	ctx := context.Background()
	g := &GenBuildReqs{Project: "p", Repo: "r", Arch: "a", Package: "x", SourceCommit: "c", Digest: "d", Requires: []string{"a"}}
	if err := s.SetGenBuildReqs(ctx, g); err != nil {
		t.Fatal(err)
	}
	g.Requires[0] = "mutated" // the store keeps its own copy
	got, err := s.ListGenBuildReqs(ctx, "p", "r", "a")
	if err != nil || len(got) != 1 || !slices.Equal(got[0].Requires, []string{"a"}) {
		t.Fatalf("got %+v, %v", got, err)
	}
	replacement := &GenBuildReqs{Project: "p", Repo: "r", Arch: "a", Package: "x", SourceCommit: "c2", Digest: "d2"}
	if err := s.SetGenBuildReqs(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.ListGenBuildReqs(ctx, "p", "r", "a"); len(got) != 1 || got[0].Digest != "d2" {
		t.Errorf("replacement not stored: %+v", got)
	}
	if got, _ = s.ListGenBuildReqs(ctx, "p", "r", "other"); len(got) != 0 {
		t.Errorf("another arch sees %+v", got)
	}
	if err := s.SetGenBuildReqs(ctx, &GenBuildReqs{Project: "p"}); err == nil {
		t.Error("an incomplete row must be refused")
	}
}
