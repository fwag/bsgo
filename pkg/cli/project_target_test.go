package cli_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/manifest"
	"github.com/openSUSE/bsgo/pkg/storage"
)

func targetStore(t *testing.T) storage.Store {
	t.Helper()
	store := storage.NewMemoryStore()
	prj := &manifest.ProjectManifest{
		SchemaVersion: "v1",
		Project:       manifest.ProjectInfo{Name: "test:prj"},
		Targets: map[string]manifest.BuildTarget{
			"standard": {Architectures: []string{"x86_64"}, Flags: manifest.TargetFlags{Build: true, Publish: true, Rebuild: "direct"}},
		},
	}
	if err := store.UpsertProject(context.Background(), prj); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestProjectTargetSet(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		wantErr     string
		wantRebuild string
		wantBlock   string
		wantChanged bool
	}{
		{name: "rebuild", args: []string{"--rebuild", "local", "--yes"}, wantRebuild: "local", wantChanged: true},
		{name: "block keeps rebuild", args: []string{"--block", "never", "--yes"}, wantRebuild: "direct", wantBlock: "never", wantChanged: true},
		{name: "both", args: []string{"--rebuild", "transitive", "--block", "all", "-y"}, wantRebuild: "transitive", wantBlock: "all", wantChanged: true},
		{name: "unchanged", args: []string{"--rebuild", "direct", "--yes"}, wantRebuild: "direct"},
		{name: "dry run stores nothing", args: []string{"--rebuild", "local", "--dry-run"}, wantRebuild: "direct", wantChanged: true},
		{name: "needs a policy", args: []string{"--yes"}, wantErr: "at least one"},
		{name: "needs yes", args: []string{"--rebuild", "local"}, wantErr: "--yes"},
		{name: "bad rebuild", args: []string{"--rebuild", "sometimes", "--yes"}, wantErr: "invalid --rebuild"},
		{name: "bad block", args: []string{"--block", "some", "--yes"}, wantErr: "invalid --block"},
		{name: "unknown target", args: []string{"--target", "nope", "--rebuild", "local", "--yes"}, wantErr: "no target"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := targetStore(t)
			args := append([]string{"target", "set", "test:prj", "--json"}, tc.args...)
			if !strings.Contains(strings.Join(tc.args, " "), "--target") {
				args = append(args, "--target", "standard")
			}
			stdout, _, err := runCLI(t, store, args...)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				Rebuild         string `json:"rebuild"`
				Block           string `json:"block"`
				PreviousRebuild string `json:"previous_rebuild"`
				Changed         bool   `json:"changed"`
				DryRun          bool   `json:"dry_run"`
			}
			if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
				t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
			}
			if doc.PreviousRebuild != "direct" || doc.Changed != tc.wantChanged {
				t.Errorf("doc = %+v", doc)
			}
			prj, err := store.GetProject(context.Background(), "test:prj")
			if err != nil {
				t.Fatal(err)
			}
			if f := prj.Targets["standard"].Flags; f.Rebuild != tc.wantRebuild || f.Block != tc.wantBlock {
				t.Errorf("stored flags %+v, want rebuild %q block %q", f, tc.wantRebuild, tc.wantBlock)
			}
		})
	}
}

func TestProjectTargetSetUnknownProject(t *testing.T) {
	_, _, err := runCLI(t, storage.NewMemoryStore(), "target", "set", "nope", "--target", "standard", "--rebuild", "local", "--yes")
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("err = %v, want project not found", err)
	}
}
