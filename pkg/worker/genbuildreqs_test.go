package worker

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
)

func TestGenBuildReqsResult(t *testing.T) {
	reqs := "(cmake(gtk4) or pkgconfig(gtk4))\npkgconfig(glib-2.0) >= 2.80\n"
	empty := ""
	binary := "a\x00b\n"
	huge := strings.Repeat("a", v1.MaxGenBuildReqsSize+1)
	tests := []struct {
		name      string
		write     *string // content of the file; nil: no file
		buildInfo *v1.BuildInfo
		wantNil   bool
		wantErr   string
	}{
		{name: "legacy job without buildinfo", write: &reqs, wantNil: true},
		{name: "no file, no dynamic build requires", buildInfo: &v1.BuildInfo{}, wantNil: true},
		{name: "new generated requires", write: &reqs, buildInfo: &v1.BuildInfo{Meta: "m", Release: "1.2"}},
		{
			name: "same requires as the job was made with", write: &reqs, wantNil: true,
			buildInfo: &v1.BuildInfo{GenBuildReqs: v1.GenBuildReqsDigest(reqs)},
		},
		{
			name: "other requires than the job was made with", write: &reqs,
			buildInfo: &v1.BuildInfo{GenBuildReqs: v1.GenBuildReqsDigest("pkgconfig(x)\n")},
		},
		{name: "empty file differs from none (bs_worker too)", write: &empty, buildInfo: &v1.BuildInfo{}},
		{name: "non printable", write: &binary, buildInfo: &v1.BuildInfo{}, wantErr: "printable"},
		{name: "too big", write: &huge, buildInfo: &v1.BuildInfo{}, wantErr: "limit"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.write != nil {
				path := filepath.Join(root, genBuildReqsPath)
				if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(*tc.write), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			job := &v1.BuildJob{BuildInfo: tc.buildInfo}
			res, err := genBuildReqsResult(root, job, "c0ffee", &bytes.Buffer{})
			switch {
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || res == nil || res.ExitCode != 1 {
					t.Fatalf("res=%+v err=%v, want failure containing %q", res, err, tc.wantErr)
				}
			case err != nil:
				t.Fatal(err)
			case tc.wantNil:
				if res != nil {
					t.Fatalf("got %+v, want nothing to report", res)
				}
			default:
				if res == nil || !res.GenBuildReqsChanged || res.GenBuildReqs != *tc.write ||
					res.SourceCommit != "c0ffee" || res.Meta != tc.buildInfo.Meta {
					t.Fatalf("got %+v", res)
				}
				phase, code := determineJobOutcome(context.Background(), nil, res)
				if phase != v1.PhaseGenBuildReqs || code != 0 {
					t.Errorf("outcome %s/%d, want %s/0", phase, code, v1.PhaseGenBuildReqs)
				}
			}
		})
	}
}

func TestGenBuildReqsStatusCarriesRequires(t *testing.T) {
	status := map[string]any{}
	addBuildProvenance(status, &ExecutionResult{GenBuildReqsChanged: true, GenBuildReqs: "a\n", SourceCommit: "c1"})
	if status["genbuildreqs"] != "a\n" || status["source_commit"] != "c1" {
		t.Errorf("status = %v", status)
	}
}
