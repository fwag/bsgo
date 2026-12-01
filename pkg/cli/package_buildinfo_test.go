package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/cli"
	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
	"github.com/openSUSE/bsgo/pkg/storage"
)

type memRecords map[string][]byte

func (m memRecords) ReadObject(_ context.Context, key string) ([]byte, error) {
	if b, ok := m[key]; ok {
		return b, nil
	}
	return nil, fmt.Errorf("no such key %s", key)
}

func seedUnit(t *testing.T, store *storage.MemoryStore, repo, flavor, state, jobID string) {
	t.Helper()
	err := store.UpsertBuildState(context.Background(), &storage.PackageBuildState{
		Project: "P:1", Repo: repo, Arch: "x86_64", Package: "bash", Flavor: flavor, State: state, JobID: jobID, Versrel: "5.2-3",
	})
	if err != nil {
		t.Fatal(err)
	}
}

func run(t *testing.T, store storage.Store, args ...string) (string, error) {
	t.Helper()
	cmd := cli.NewRootCommand(store)
	out := new(bytes.Buffer)
	cmd.SetOut(out)
	cmd.SetErr(new(bytes.Buffer))
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func TestPackageBuildinfo(t *testing.T) {
	job := v1.BuildJob{
		JobID: "job-1", Project: "P:1", Package: "bash", Target: "standard", Architecture: "x86_64",
		Source:    v1.SourceSpec{GitURL: "https://git/bash", CommitSHA: "abc123", RecipePath: "bash.spec"},
		Resources: v1.ResourceRequirements{VCPUs: 4, MemoryMB: 8192, SandboxType: "nspawn"},
		BuildInfo: &v1.BuildInfo{
			Config: "Macros:\n", Release: "3", Meta: "meta1",
			Bdeps: []v1.Bdep{
				{Name: "glibc", Version: "2.38", Release: "1", Arch: "x86_64", Preinstall: true, Source: v1.BdepSource{S3Key: "repos/glibc.rpm"}},
				{Name: "gcc", Epoch: "1", Version: "13", Release: "2", Arch: "x86_64", Source: v1.BdepSource{URL: "https://dod/gcc.rpm"}},
			},
		},
	}
	raw, _ := json.Marshal(job)
	records := memRecords{"jobs/job-1/_buildjob.json": raw}
	restore := cli.SetJobRecordsForTest(records)
	defer restore()

	store := storage.NewMemoryStore()
	seedUnit(t, store, "standard", "", "succeeded", "job-1")

	t.Run("human", func(t *testing.T) {
		out, err := run(t, store, "package", "buildinfo", "P:1/bash")
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"job:           job-1", "commit:        abc123", "recipe:        bash.spec", "versrel:       5.2-3",
			"glibc-2.38-1.x86_64  repo:repos/glibc.rpm  [preinstall]", "gcc-1:13-2.x86_64  url:https://dod/gcc.rpm"} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in\n%s", want, out)
			}
		}
	})
	t.Run("json is deterministic and plain", func(t *testing.T) {
		a, err := run(t, store, "package", "buildinfo", "P:1/bash", "--json")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := run(t, store, "package", "buildinfo", "P:1/bash", "--json")
		if a != b || strings.Contains(a, "\x1b[") {
			t.Fatalf("not deterministic or has ANSI:\n%s", a)
		}
		var got cli.PackageBuildInfo
		if err := json.Unmarshal([]byte(a), &got); err != nil {
			t.Fatal(err)
		}
		if got.JobID != "job-1" || len(got.Bdeps) != 2 || got.ConfigSHA256 == "" || got.Bdeps[1].Origin != "url:https://dod/gcc.rpm" {
			t.Errorf("unexpected: %+v", got)
		}
	})
	t.Run("job without stored record", func(t *testing.T) {
		seedUnit(t, store, "standard", "", "failed", "job-old")
		_, err := run(t, store, "package", "buildinfo", "P:1/bash")
		if err == nil || !strings.Contains(err.Error(), "no stored job for job-old") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("excluded repo without job is not ambiguous", func(t *testing.T) {
		seedUnit(t, store, "standard", "", "succeeded", "job-1")
		seedUnit(t, store, "excl", "", "excluded", "")
		out, err := run(t, store, "package", "buildinfo", "P:1/bash")
		if err != nil || !strings.Contains(out, "job:           job-1") {
			t.Fatalf("err = %v, out:\n%s", err, out)
		}
	})
	t.Run("ambiguous unit needs repo", func(t *testing.T) {
		seedUnit(t, store, "other", "", "succeeded", "job-2")
		_, err := run(t, store, "package", "buildinfo", "P:1/bash")
		if err == nil || !strings.Contains(err.Error(), "--repo and --arch") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestPackageBuildlog(t *testing.T) {
	var gotPath, gotQuery string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		_, _ = fmt.Fprint(w, "data: a\n\ndata: b\n\ndata: c\n\n")
	}))
	defer ts.Close()

	store := storage.NewMemoryStore()
	seedUnit(t, store, "standard", "", "failed", "job-f")
	seedUnit(t, store, "run", "", "building", "job-r")
	seedUnit(t, store, "standard", "fl", "succeeded", "job-fl")

	tests := []struct {
		name      string
		args      []string
		wantOut   string
		wantPath  string
		wantQuery string
		wantErr   string
	}{
		{name: "finished unit", args: []string{"P:1/bash", "--repo", "standard"}, wantOut: "a\nb\nc\n", wantPath: "/api/v1/jobs/job-f/logs"},
		{name: "last lines", args: []string{"P:1/bash", "--repo", "standard", "-l", "2"}, wantOut: "b\nc\n", wantPath: "/api/v1/jobs/job-f/logs"},
		{name: "running unit follows", args: []string{"P:1/bash", "--repo", "run"}, wantOut: "a\nb\nc\n", wantPath: "/api/v1/jobs/job-r/logs", wantQuery: "follow=1"},
		{name: "flavor", args: []string{"P:1/bash:fl"}, wantOut: "a\nb\nc\n", wantPath: "/api/v1/jobs/job-fl/logs"},
		{name: "explicit job", args: []string{"P:1/bash", "--job", "job-x"}, wantOut: "a\nb\nc\n", wantPath: "/api/v1/jobs/job-x/logs"},
		{name: "json", args: []string{"P:1/bash", "--job", "j", "--json", "-l", "1"}, wantOut: "{\"job_id\":\"j\",\"log\":\"c\"}\n", wantPath: "/api/v1/jobs/j/logs"},
		{name: "ambiguous", args: []string{"P:1/bash"}, wantErr: "--repo and --arch"},
		{name: "unknown", args: []string{"P:1/nope"}, wantErr: "no build state"},
		{name: "follow with last lines", args: []string{"P:1/bash", "--job", "j", "-f", "-l", "3"}, wantErr: "cannot be combined"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotPath, gotQuery = "", ""
			out, err := run(t, store, append([]string{"package", "buildlog", "--server", ts.URL}, tc.args...)...)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if out != tc.wantOut || gotPath != tc.wantPath || gotQuery != tc.wantQuery {
				t.Errorf("out %q path %q query %q; want %q %q %q", out, gotPath, gotQuery, tc.wantOut, tc.wantPath, tc.wantQuery)
			}
		})
	}
}
