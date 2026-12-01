package worker

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
	"github.com/openSUSE/bsgo/pkg/signing"
)

func TestWorkerConstantsMatchSigning(t *testing.T) {
	if projectCertName != signing.ProjectCert {
		t.Errorf("projectCertName = %q, signing.ProjectCert = %q", projectCertName, signing.ProjectCert)
	}
}

func TestRecipeNeedsSSLCert(t *testing.T) {
	tests := []struct {
		name, recipe string
		want         bool
	}{
		{"spec comment", "Name: k\n# needssslcertforbuild\nVersion: 1\n", true},
		{"spaces", "#   needssslcertforbuild  \nName: k\n", true},
		{"crlf", "# needssslcertforbuild\r\nName: k\r\n", true},
		{"dsc tag", "Source: k\nObs: needssslcertforbuild\n", true},
		{"no marker", "Name: k\nBuildRequires: pesign-obs-integration\n", false},
		{"marker in the middle of a line", "Name: k # needssslcertforbuild\n", false},
		{"other marker", "# needssslcertforbuild2\n", false},
		{"other obs marker", "# needspubkeyforbuild\n", false},
		{"empty", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "k.spec")
			if err := os.WriteFile(p, []byte(tc.recipe), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := recipeNeedsSSLCert(p); got != tc.want {
				t.Errorf("recipeNeedsSSLCert = %v, want %v", got, tc.want)
			}
		})
	}
	if recipeNeedsSSLCert(filepath.Join(t.TempDir(), "missing.spec")) {
		t.Error("a missing recipe asks for nothing")
	}
}

func TestWriteProjectCert(t *testing.T) {
	const pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
	tests := []struct {
		name, recipe, cert string
		nilInfo            bool
		want               bool
	}{
		{name: "marker and cert", recipe: "# needssslcertforbuild\n", cert: pem, want: true},
		{name: "marker without cert", recipe: "# needssslcertforbuild\n"},
		{name: "cert without marker", recipe: "Name: x\n", cert: pem},
		{name: "no buildinfo", recipe: "# needssslcertforbuild\n", nilInfo: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			spec := filepath.Join(dir, "k.spec")
			if err := os.WriteFile(spec, []byte(tc.recipe), 0o600); err != nil {
				t.Fatal(err)
			}
			bi := &v1.BuildInfo{SSLCert: tc.cert}
			if tc.nilInfo {
				bi = nil
			}
			if err := writeProjectCert(dir, spec, bi, io.Discard); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(dir, projectCertName))
			if tc.want != (err == nil) {
				t.Fatalf("cert written = %v, want %v", err == nil, tc.want)
			}
			if tc.want && string(got) != pem {
				t.Errorf("cert = %q", got)
			}
		})
	}
}

func TestSetupKVMSourcesWritesProjectCert(t *testing.T) {
	work := t.TempDir()
	gitT(t, work, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(work, "k.spec"), []byte("# needssslcertforbuild\nName: k\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitT(t, work, "add", ".")
	gitT(t, work, "commit", "-q", "-m", "c")
	id := gitT(t, work, "rev-parse", "HEAD")
	job := &v1.BuildJob{
		JobID:     "j",
		Source:    v1.SourceSpec{GitURL: work, RecipePath: "k.spec"},
		BuildInfo: &v1.BuildInfo{SourceCommit: id, SSLCert: "CERT\n"},
	}
	jobDir := t.TempDir()
	s := &ProcessSandbox{WorkDir: t.TempDir()}
	if _, _, err := s.setupKVMSources(context.Background(), job, jobDir, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(jobDir, "sources", projectCertName)); string(got) != "CERT\n" {
		t.Errorf("cert = %q", got)
	}
	job.BuildInfo.SSLCert = ""
	if _, _, err := s.setupKVMSources(context.Background(), job, jobDir, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(jobDir, "sources", projectCertName)); err == nil {
		t.Error("a job without certificate must not get one")
	}
}

func TestStageOtherFiles(t *testing.T) {
	buildRoot := t.TempDir()
	other := filepath.Join(buildRoot, otherDir)
	if err := os.MkdirAll(filepath.Join(other, "subdir"), 0o750); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"k.cpio.rsasign":        "archive",
		"pesign-repackage.spec": "Name: r\n",
		"make-stderr.log":       "log",
		"debug.rpm":             "rpm", // collected as an RPM, not here
		"_generated_buildreqs":  "x",
		"_slsa_provenance.json": "forged",
		"bininfo.json":          "forged",
		"build.log":             "forged",
		"_buildjob.json":        "forged",
		"_projectcert.crt":      "forged",
		"_statistics":           "stats",
	}
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(other, n), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(other, "link")); err != nil {
		t.Fatal(err)
	}
	withCert := &v1.BuildJob{BuildInfo: &v1.BuildInfo{SSLCert: "c"}}
	tests := []struct {
		name string
		job  *v1.BuildJob
		want map[string]string
	}{
		{"enabled", withCert, map[string]string{
			"k.cpio.rsasign": "archive", "pesign-repackage.spec": "Name: r\n", "make-stderr.log": "log"}},
		{"no certificate: nothing", &v1.BuildJob{BuildInfo: &v1.BuildInfo{}}, nil},
		{"follow-up: nothing", &v1.BuildJob{BuildInfo: &v1.BuildInfo{SSLCert: "c"}, Followup: &v1.Followup{}}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pkgDir := t.TempDir()
			got, err := stageOtherFiles(tc.job, buildRoot, pkgDir, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("staged %d files %v, want %d", len(got), got, len(tc.want))
			}
			for _, a := range got {
				content, ok := tc.want[a.Filename]
				if !ok {
					t.Errorf("unexpected %s", a.Filename)
					continue
				}
				if a.SHA256 != shaOf([]byte(content)) || a.SizeBytes != int64(len(content)) {
					t.Errorf("%s: digest or size wrong: %+v", a.Filename, a)
				}
				if data, _ := os.ReadFile(filepath.Join(pkgDir, a.Filename)); string(data) != content {
					t.Errorf("%s in pkgDir = %q", a.Filename, data)
				}
			}
		})
	}
}

func TestStageOtherFilesWithoutOtherDir(t *testing.T) {
	job := &v1.BuildJob{BuildInfo: &v1.BuildInfo{SSLCert: "c"}}
	got, err := stageOtherFiles(job, t.TempDir(), t.TempDir(), io.Discard)
	if err != nil || got != nil {
		t.Errorf("got %v, %v", got, err)
	}
}

func hermeticJob(cert string) *v1.BuildJob {
	bi := fixtureBuildInfo()
	bi.SSLCert = cert
	return &v1.BuildJob{JobID: "j1", Project: "P", Package: "kernel", Target: "T", Architecture: "A", BuildInfo: bi}
}

func publishWithOther(t *testing.T, job *v1.BuildJob, other map[string]string) (*ExecutionResult, *memStore) {
	t.Helper()
	jobDir := t.TempDir()
	pkgDir := filepath.Join(jobDir, "packages")
	buildRoot := filepath.Join(jobDir, "build-root")
	if err := os.MkdirAll(pkgDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(buildRoot, otherDir), 0o750); err != nil {
		t.Fatal(err)
	}
	for n, c := range other {
		if err := os.WriteFile(filepath.Join(buildRoot, otherDir, n), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	store := newMemStore()
	s := &ProcessSandbox{WorkDir: t.TempDir(), S3Storage: store}
	res, err := s.publishHermeticResults(context.Background(), buildRoot, jobDir, pkgDir, job, nil, job.BuildInfo.SourceCommit, io.Discard, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return res, store
}

func TestPublishHermeticResultsStagesRSASign(t *testing.T) {
	job := hermeticJob("CERT")
	res, store := publishWithOther(t, job, map[string]string{
		"k.cpio.rsasign": "archive", "pesign-repackage.spec": "Name: r\n", "_statistics": "s",
	})
	stage := "artifacts/P/T/A/kernel:gcc13/followup-j1/"
	for _, n := range []string{"k.cpio.rsasign", "pesign-repackage.spec", "_slsa_provenance.json", "_statistics", "_buildjob.json"} {
		if _, ok := store.objects[stage+n]; !ok {
			t.Errorf("%s%s not uploaded; have %v", stage, n, keys(store))
		}
	}
	for k := range store.objects {
		if !strings.HasPrefix(k, stage) {
			t.Errorf("%s is outside the staging prefix", k)
		}
	}
	for _, a := range res.Artifacts {
		if a.S3Key != stage+a.Filename {
			t.Errorf("artifact %s reports key %s", a.Filename, a.S3Key)
		}
	}
	var stored v1.BuildJob
	if err := json.Unmarshal(store.objects[stage+"_buildjob.json"], &stored); err != nil {
		t.Fatal(err)
	}
	if stored.JobID != "j1" || stored.BuildInfo == nil || stored.BuildInfo.SSLCert != "CERT" || stored.Followup != nil {
		t.Errorf("stored job = %+v", stored)
	}
}

func TestPublishHermeticResultsOtherWithoutRSASign(t *testing.T) {
	_, store := publishWithOther(t, hermeticJob("CERT"), map[string]string{"make-stderr.log": "x"})
	unit := "artifacts/P/T/A/kernel:gcc13/"
	if _, ok := store.objects[unit+"make-stderr.log"]; !ok {
		t.Errorf("OTHER file missing from the unit prefix: %v", keys(store))
	}
	if _, ok := store.objects[unit+"_buildjob.json"]; ok {
		t.Error("no rsasign result: no _buildjob.json")
	}
}

// Without a certificate (flag off) the results are what they were before.
func TestPublishHermeticResultsWithoutCertUnchanged(t *testing.T) {
	_, store := publishWithOther(t, hermeticJob(""), map[string]string{
		"k.cpio.rsasign": "archive", "make-stderr.log": "x", "_statistics": "s",
	})
	unit := "artifacts/P/T/A/kernel:gcc13/"
	want := map[string]bool{unit + "_slsa_provenance.json": true, unit + "_statistics": true}
	if len(store.objects) != len(want) {
		t.Fatalf("objects %v, want %v", keys(store), want)
	}
	for k := range store.objects {
		if !want[k] {
			t.Errorf("unexpected object %s", k)
		}
	}
}
