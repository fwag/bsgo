package worker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
)

func TestArchiveJobRecord(t *testing.T) {
	tests := []struct {
		name     string
		withLog  bool
		noStore  bool
		wantKeys []string
	}{
		{name: "log and job", withLog: true, wantKeys: []string{"jobs/j1/build.log", "jobs/j1/_buildjob.json"}},
		{name: "no log file", wantKeys: []string{"jobs/j1/_buildjob.json"}},
		{name: "no object store", withLog: true, noStore: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.withLog {
				if err := os.WriteFile(filepath.Join(dir, "build.log"), []byte("boom\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			store := newMemStore()
			s := &ProcessSandbox{S3Storage: store}
			if tc.noStore {
				s.S3Storage = nil
			}
			job := &v1.BuildJob{JobID: "j1", Package: "p"}
			s.archiveJobRecord(context.Background(), job, dir)

			if len(store.objects) != len(tc.wantKeys) {
				t.Fatalf("got %d objects, want %v", len(store.objects), tc.wantKeys)
			}
			for _, k := range tc.wantKeys {
				if _, ok := store.objects[k]; !ok {
					t.Errorf("missing %s", k)
				}
			}
			if raw, ok := store.objects["jobs/j1/_buildjob.json"]; ok {
				var got v1.BuildJob
				if err := json.Unmarshal(raw, &got); err != nil || got.JobID != "j1" {
					t.Errorf("stored job: %v %+v", err, got)
				}
			}
		})
	}
}
