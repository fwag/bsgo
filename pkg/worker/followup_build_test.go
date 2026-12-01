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

func TestMaxFollowupStepsMatchesSigning(t *testing.T) {
	if maxFollowupSteps != signing.MaxFollowups {
		t.Errorf("maxFollowupSteps = %d, signing.MaxFollowups = %d", maxFollowupSteps, signing.MaxFollowups)
	}
}

const fuStage = "artifacts/P/T/A/kernel:gcc13/followup-j1/"

func fuJob(inputs map[string]string) (*v1.BuildJob, *memStore) {
	store := newMemStore()
	job := hermeticJob("JOBCERT\n")
	job.Followup = &v1.Followup{File: "pesign-repackage.spec", Step: 1, ProvenanceKey: fuStage + "_slsa_provenance.json"}
	for name, content := range inputs {
		store.objects[fuStage+name] = []byte(content)
		job.Followup.Inputs = append(job.Followup.Inputs, v1.FollowupInput{
			Filename: name, S3Key: fuStage + name, SHA256: shaOf([]byte(content)), Size: int64(len(content)),
		})
	}
	return job, store
}

func TestSetupFollowupSources(t *testing.T) {
	inputs := map[string]string{
		"pesign-repackage.spec": "Name: r\n", "kernel-1.rpm": "rpm", "k.cpio.rsasign": "arc", "k.cpio.rsasign.sig": "sig",
	}
	job, store := fuJob(inputs)
	s := &ProcessSandbox{WorkDir: t.TempDir(), S3Storage: store}
	dir := t.TempDir()
	spec, commit, err := s.setupFollowupSources(context.Background(), job, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if spec != filepath.Join(dir, "pesign-repackage.spec") || commit != job.BuildInfo.SourceCommit {
		t.Errorf("spec %s commit %s", spec, commit)
	}
	for name, content := range inputs {
		if got, _ := os.ReadFile(filepath.Join(dir, name)); string(got) != content {
			t.Errorf("%s = %q, want %q", name, got, content)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(dir, projectCertName)); string(got) != "JOBCERT\n" {
		t.Errorf("cert of the job = %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != len(inputs)+1 {
		t.Errorf("source dir has %d entries, want %d (no temporary or metadata files)", len(entries), len(inputs)+1)
	}
}

func TestSetupFollowupSourcesCertInputWins(t *testing.T) {
	job, store := fuJob(map[string]string{"pesign-repackage.spec": "x", projectCertName: "SIGNCERT\n"})
	s := &ProcessSandbox{S3Storage: store}
	dir := t.TempDir()
	if _, _, err := s.setupFollowupSources(context.Background(), job, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, projectCertName)); string(got) != "SIGNCERT\n" {
		t.Errorf("cert = %q, the one the signatures belong to must win", got)
	}
}

func TestSetupFollowupSourcesFailures(t *testing.T) {
	base := map[string]string{"pesign-repackage.spec": "Name: r\n", "k.rpm": "rpm"}
	tests := []struct {
		name   string
		mutate func(job *v1.BuildJob, store *memStore)
	}{
		{"sha256 mismatch", func(j *v1.BuildJob, _ *memStore) { j.Followup.Inputs[1].SHA256 = shaOf([]byte("other")) }},
		{"size mismatch", func(j *v1.BuildJob, _ *memStore) { j.Followup.Inputs[1].Size++ }},
		{"object missing", func(_ *v1.BuildJob, s *memStore) { clear(s.objects) }},
		{"no store", func(j *v1.BuildJob, s *memStore) { j.Followup.Step = 1; s.objects = nil }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			job, store := fuJob(base)
			tc.mutate(job, store)
			sb := &ProcessSandbox{S3Storage: store}
			if tc.name == "no store" {
				sb.S3Storage = nil
			}
			dir := t.TempDir()
			if _, _, err := sb.setupFollowupSources(context.Background(), job, dir, io.Discard); err == nil {
				t.Fatal("expected failure")
			}
		})
	}
}

func TestValidateFollowup(t *testing.T) {
	ok := map[string]string{"pesign-repackage.spec": "s", "a.rpm": "r"}
	tests := []struct {
		name    string
		mutate  func(j *v1.BuildJob)
		wantErr bool
	}{
		{"valid", func(*v1.BuildJob) {}, false},
		{"no buildinfo", func(j *v1.BuildJob) { j.BuildInfo = nil }, true},
		{"step 0", func(j *v1.BuildJob) { j.Followup.Step = 0 }, true},
		{"step 4", func(j *v1.BuildJob) { j.Followup.Step = 4 }, true},
		{"step 3", func(j *v1.BuildJob) { j.Followup.Step = 3 }, false},
		{"recipe is not a spec", func(j *v1.BuildJob) { j.Followup.File = "a.rpm" }, true},
		{"recipe with a path", func(j *v1.BuildJob) { j.Followup.File = "../x.spec" }, true},
		{"recipe not among inputs", func(j *v1.BuildJob) { j.Followup.File = "other.spec" }, true},
		{"input with a path", func(j *v1.BuildJob) { j.Followup.Inputs[1].Filename = "../evil" }, true},
		{"input named like a worker file", func(j *v1.BuildJob) { j.Followup.Inputs[1].Filename = "bininfo.json" }, true},
		{"input key outside the staging prefix", func(j *v1.BuildJob) { j.Followup.Inputs[1].S3Key = "artifacts/P/T/A/kernel:gcc13/a.rpm" }, true},
		{"input key of another job", func(j *v1.BuildJob) {
			j.Followup.Inputs[1].S3Key = strings.Replace(j.Followup.Inputs[1].S3Key, "j1", "j2", 1)
		}, true},
		{"input without sha256", func(j *v1.BuildJob) { j.Followup.Inputs[1].SHA256 = "" }, true},
		{"input with non-hex sha256", func(j *v1.BuildJob) { j.Followup.Inputs[1].SHA256 = strings.Repeat("z", 64) }, true},
		{"duplicate input", func(j *v1.BuildJob) { j.Followup.Inputs = append(j.Followup.Inputs, j.Followup.Inputs[1]) }, true},
		{"provenance outside", func(j *v1.BuildJob) { j.Followup.ProvenanceKey = "artifacts/other/_slsa_provenance.json" }, true},
		{"no provenance is fine", func(j *v1.BuildJob) { j.Followup.ProvenanceKey = "" }, false},
		{"certificate input is allowed", func(j *v1.BuildJob) { j.Followup.Inputs[1].Filename = projectCertName }, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			job, _ := fuJob(ok)
			// stable order: spec first
			if job.Followup.Inputs[0].Filename != "pesign-repackage.spec" {
				job.Followup.Inputs[0], job.Followup.Inputs[1] = job.Followup.Inputs[1], job.Followup.Inputs[0]
			}
			tc.mutate(job)
			if err := validateFollowup(job); (err != nil) != tc.wantErr {
				t.Errorf("err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestPublishFollowupResults(t *testing.T) {
	first := v1.GenerateSLSAProvenance(hermeticJob("c"), []v1.ChrootRPM{{Filename: "old.rpm", SHA256: shaOf([]byte("old"))}},
		"bsgo-worker", time.Now().Add(-time.Hour), time.Now().Add(-time.Minute))
	firstJSON, _ := json.Marshal(first)
	job, store := fuJob(map[string]string{"pesign-repackage.spec": "s", "k.rpm": "r"})
	store.objects[fuStage+"_slsa_provenance.json"] = firstJSON

	jobDir := t.TempDir()
	pkgDir := filepath.Join(jobDir, "packages")
	buildRoot := filepath.Join(jobDir, "build-root")
	if err := os.MkdirAll(filepath.Join(buildRoot, otherDir), 0o750); err != nil {
		t.Fatal(err)
	}
	// leftovers a follow-up must not publish
	for _, n := range []string{"k.cpio.rsasign", "x.log"} {
		if err := os.WriteFile(filepath.Join(buildRoot, otherDir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(pkgDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "kernel-1.rpm"), []byte("final"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The RPM is junk, so no bininfo: use the no-RPM path for the store and
	// give the subject through an artifact entry that is no .rpm.
	arts := []v1.ChrootRPM{{Filename: "final.bin", SHA256: shaOf([]byte("final")), SizeBytes: 5}}
	if err := os.WriteFile(filepath.Join(pkgDir, "final.bin"), []byte("final"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &ProcessSandbox{WorkDir: t.TempDir(), S3Storage: store}
	res, err := s.publishHermeticResults(context.Background(), buildRoot, jobDir, pkgDir, job, arts, job.BuildInfo.SourceCommit, io.Discard, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	unit := "artifacts/P/T/A/kernel:gcc13/"
	for _, a := range res.Artifacts {
		if a.S3Key != unit+a.Filename {
			t.Errorf("%s uploaded to %s, want the unit prefix", a.Filename, a.S3Key)
		}
	}
	for _, name := range []string{"k.cpio.rsasign", "x.log", "_buildjob.json"} {
		if _, ok := store.objects[unit+name]; ok {
			t.Errorf("follow-up published %s", name)
		}
	}
	var st v1.InTotoStatement
	if err := json.Unmarshal(store.objects[unit+"_slsa_provenance.json"], &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Subject) != 1 || st.Subject[0].Name != "final.bin" || st.Subject[0].Digest["sha256"] != shaOf([]byte("final")) {
		t.Errorf("subjects = %+v", st.Subject)
	}
	fu, _ := st.Predicate.BuildDefinition.InternalParameters["followup"].(map[string]any)
	if fu["file"] != "pesign-repackage.spec" || fu["step"] != float64(1) {
		t.Errorf("internalParameters.followup = %v", fu)
	}
	if st.Predicate.RunDetails.Metadata.StartedOn != first.Predicate.RunDetails.Metadata.StartedOn {
		t.Error("the follow-up must keep the start of the first phase")
	}
}

func TestProvenanceForFollowupErrors(t *testing.T) {
	job, store := fuJob(map[string]string{"pesign-repackage.spec": "s"})
	s := &ProcessSandbox{S3Storage: store}
	if _, err := s.provenanceFor(context.Background(), job, nil, time.Now()); err == nil {
		t.Error("a missing first-phase statement must fail the follow-up")
	}
	store.objects[job.Followup.ProvenanceKey] = []byte("{not json")
	if _, err := s.provenanceFor(context.Background(), job, nil, time.Now()); err == nil {
		t.Error("an unreadable first-phase statement must fail the follow-up")
	}
	job.Followup.ProvenanceKey = ""
	st, err := s.provenanceFor(context.Background(), job, nil, time.Now())
	if err != nil || st.Predicate.BuildDefinition.InternalParameters["followup"] == nil {
		t.Errorf("without a first-phase statement a fresh one with the follow-up is made: %v %+v", err, st)
	}
}

func TestArtifactPatternsFor(t *testing.T) {
	other := filepath.Join("root", otherDir, "*.rpm")
	tests := []struct {
		name string
		job  *v1.BuildJob
		want bool
	}{
		{"ordinary job", &v1.BuildJob{BuildInfo: &v1.BuildInfo{}}, false},
		{"first phase of the signing flow", &v1.BuildJob{BuildInfo: &v1.BuildInfo{SSLCert: "c"}}, true},
		{"follow-up", &v1.BuildJob{BuildInfo: &v1.BuildInfo{}, Followup: &v1.Followup{}}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			has := false
			for _, p := range artifactPatternsFor("root", tc.job) {
				has = has || p == other
			}
			if has != tc.want {
				t.Errorf("OTHER/*.rpm searched = %v, want %v", has, tc.want)
			}
		})
	}
}
