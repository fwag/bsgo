package jobstatus_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
	"github.com/openSUSE/bsgo/pkg/scheduler/jobstatus"
	"github.com/openSUSE/bsgo/pkg/storage"
)

func TestHandleGenBuildReqs(t *testing.T) {
	message := func(commit, reqs string) string {
		b, err := json.Marshal(map[string]any{
			"job_id": "job-1", "project": "p", "package": "foo:mini", "target": "std", "architecture": "x86_64",
			"phase": v1.PhaseGenBuildReqs, "source_commit": commit, "genbuildreqs": reqs,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	reqs := "(cmake(gtk4) or pkgconfig(gtk4))\npkgconfig(glib-2.0) >= 2.80\n"
	tests := []struct {
		name        string
		msg         string
		wantState   string
		wantDetails string
		wantStored  bool
	}{
		{"stores the requires and leaves the unit to the checker", message("c1", reqs),
			storage.StateBlocked, storage.DetailsGenBuildReqs, true},
		{"no requires at all is a result too", message("c1", ""), storage.StateBlocked, storage.DetailsGenBuildReqs, true},
		{"unprintable requires fail the job", message("c1", "a\x01\n"), storage.StateFailed, "printable", false},
		{"without a commit they cannot be bound to a source", message("", reqs), storage.StateFailed, "source commit", false},
		{"too many bytes", message("c1", strings.Repeat("a", v1.MaxGenBuildReqsSize+1)), storage.StateFailed, "limit", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := storage.NewMemoryStore()
			if err := store.UpsertBuildState(ctx, &storage.PackageBuildState{
				Project: "p", Repo: "std", Arch: "x86_64", Package: "foo", Flavor: "mini",
				State: storage.StateBuilding, JobID: "job-1", SourceCommit: "c1", Meta: "m1",
			}); err != nil {
				t.Fatal(err)
			}
			dirty := &fakeDirty{}
			h := &jobstatus.Handler{Store: store, Integrator: &fakeIntegrator{}, Dirty: dirty}
			if err := h.Handle(ctx, []byte(tc.msg)); err != nil {
				t.Fatal(err)
			}
			row, err := store.GetBuildState(ctx, "p", "std", "x86_64", "foo", "mini")
			if err != nil {
				t.Fatal(err)
			}
			if row.State != tc.wantState || !strings.Contains(row.Details, tc.wantDetails) {
				t.Errorf("row %s %q, want %s containing %q", row.State, row.Details, tc.wantState, tc.wantDetails)
			}
			if len(dirty.prpas) != 1 {
				t.Errorf("the prpa must be checked again, got %d marks", len(dirty.prpas))
			}
			stored, err := store.ListGenBuildReqs(ctx, "p", "std", "x86_64")
			if err != nil {
				t.Fatal(err)
			}
			if !tc.wantStored {
				if len(stored) != 0 {
					t.Errorf("stored %+v, want nothing", stored)
				}
				return
			}
			if len(stored) != 1 || stored[0].Package != "foo" || stored[0].Flavor != "mini" || stored[0].SourceCommit != "c1" {
				t.Fatalf("stored %+v", stored)
			}
			if !slices.Equal(stored[0].Requires, v1.ParseGenBuildReqs(reqsOf(t, tc.msg))) {
				t.Errorf("requires %q", stored[0].Requires)
			}
		})
	}
}

func reqsOf(t *testing.T, msg string) string {
	t.Helper()
	var m struct {
		GenBuildReqs string `json:"genbuildreqs"`
	}
	if err := json.Unmarshal([]byte(msg), &m); err != nil {
		t.Fatal(err)
	}
	return m.GenBuildReqs
}
