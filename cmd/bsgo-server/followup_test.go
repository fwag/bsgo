package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/openSUSE/bsgo/pkg/dispatcher"
	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
	"github.com/openSUSE/bsgo/pkg/scheduler/indexer"
	"github.com/openSUSE/bsgo/pkg/signing"
)

const stage = "artifacts/p/std/x86_64/kernel:default/followup-j1/"

func stagedArtifacts() []indexer.Artifact {
	var out []indexer.Artifact
	for _, n := range []string{
		"kernel.rpm", "k.cpio.rsasign", "k.cpio.rsasign.sig", "pesign-repackage.spec", "_projectcert.crt",
		"bininfo.json", "_slsa_provenance.json", "build.log", "_statistics", "_buildjob.json",
	} {
		out = append(out, indexer.Artifact{Filename: n, S3Key: stage + n, SHA256: "sha-" + n, Size: int64(len(n))})
	}
	return out
}

func storedJob() *v1.BuildJob {
	return &v1.BuildJob{JobID: "j1", Project: "p", Package: "kernel:default", Target: "std", Architecture: "x86_64",
		BuildInfo: &v1.BuildInfo{Config: "c", SSLCert: "CERT"}}
}

func answer() signing.Job {
	return signing.Job{
		JobID: "j1", Project: "p", Package: "kernel:default", Target: "std", Architecture: "x86_64",
		Mode: signing.ModeRSASign, Followup: &signing.Followup{File: "pesign-repackage.spec", Step: 1}, Artifacts: stagedArtifacts(),
	}
}

func TestFollowupJob(t *testing.T) {
	job, err := followupJob(storedJob(), answer())
	if err != nil {
		t.Fatal(err)
	}
	fu := job.Followup
	if fu == nil || fu.File != "pesign-repackage.spec" || fu.Step != 1 {
		t.Fatalf("follow-up = %+v", fu)
	}
	if fu.LogKey != stage+"build.log" || fu.ProvenanceKey != stage+"_slsa_provenance.json" {
		t.Errorf("log %q provenance %q", fu.LogKey, fu.ProvenanceKey)
	}
	var names []string
	for _, in := range fu.Inputs {
		names = append(names, in.Filename)
		if in.S3Key != stage+in.Filename || in.SHA256 != "sha-"+in.Filename || in.Size != int64(len(in.Filename)) {
			t.Errorf("input %+v", in)
		}
	}
	want := "_projectcert.crt k.cpio.rsasign k.cpio.rsasign.sig kernel.rpm pesign-repackage.spec"
	if strings.Join(names, " ") != want {
		t.Errorf("inputs %v, want %s (no worker metadata, sorted)", names, want)
	}
	if job.JobID != "j1" || job.BuildInfo.SSLCert != "CERT" {
		t.Errorf("job lost its identity or buildinfo: %+v", job)
	}
}

func TestFollowupJobRejects(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(stored *v1.BuildJob, j *signing.Job)
	}{
		{"other job id", func(s *v1.BuildJob, _ *signing.Job) { s.JobID = "j2" }},
		{"other project", func(s *v1.BuildJob, _ *signing.Job) { s.Project = "q" }},
		{"other package", func(s *v1.BuildJob, _ *signing.Job) { s.Package = "x" }},
		{"stored job is a follow-up", func(s *v1.BuildJob, _ *signing.Job) { s.Followup = &v1.Followup{} }},
		{"stored job has no buildinfo", func(s *v1.BuildJob, _ *signing.Job) { s.BuildInfo = nil }},
		{"artifact outside the staging directory", func(_ *v1.BuildJob, j *signing.Job) {
			j.Artifacts[0].S3Key = "artifacts/p/std/x86_64/kernel:default/kernel.rpm"
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stored, j := storedJob(), answer()
			tc.mutate(stored, &j)
			if _, err := followupJob(stored, j); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

type memObjects map[string][]byte

func (m memObjects) GetObject(_ context.Context, key string) ([]byte, error) {
	if d, ok := m[key]; ok {
		return d, nil
	}
	return nil, errors.New("no such key " + key)
}

type captureStream struct {
	data [][]byte
	err  error
}

func (c *captureStream) Publish(_ context.Context, subject string, payload []byte, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	if c.err != nil {
		return nil, c.err
	}
	if subject != "bsgo.jobs.pending" {
		return nil, errors.New("wrong subject " + subject)
	}
	c.data = append(c.data, payload)
	return &jetstream.PubAck{}, nil
}

func TestFollowupMsgID(t *testing.T) {
	if got := followupMsgID("j1", 2); got != "j1#followup2" {
		t.Errorf("message ID = %q", got)
	}
}

func TestFollowupQueueEnqueue(t *testing.T) {
	stored, _ := json.Marshal(storedJob())
	tests := []struct {
		name        string
		objects     memObjects
		streamErr   error
		wantErr     bool
		wantQueued  bool
		wantPublish int
	}{
		{"publishes and enqueues", memObjects{stage + "_buildjob.json": stored}, nil, false, true, 1},
		{"stored job missing", memObjects{}, nil, true, false, 0},
		{"stored job unreadable", memObjects{stage + "_buildjob.json": []byte("{")}, nil, true, false, 0},
		{"publish failure", memObjects{stage + "_buildjob.json": stored}, errors.New("nats down"), true, false, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			disp := dispatcher.NewDispatcher(dispatcher.NewFuncPublisher(func(string, []byte) {}), time.Minute)
			stream := &captureStream{err: tc.streamErr}
			q := &followupQueue{js: stream, disp: disp, objects: tc.objects}
			err := q.Enqueue(context.Background(), answer())
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if got := disp.Tracks("j1"); got != tc.wantQueued {
				t.Errorf("dispatcher tracks job = %v, want %v", got, tc.wantQueued)
			}
			if len(stream.data) != tc.wantPublish {
				t.Fatalf("published %d messages, want %d", len(stream.data), tc.wantPublish)
			}
			if tc.wantPublish == 1 {
				var job v1.BuildJob
				if err := json.Unmarshal(stream.data[0], &job); err != nil {
					t.Fatal(err)
				}
				if job.Followup == nil || job.Followup.Step != 1 || len(job.Followup.Inputs) != 5 {
					t.Errorf("published %+v", job.Followup)
				}
			}
		})
	}
}

func TestFollowupQueueRejectsAnswerWithoutFollowup(t *testing.T) {
	q := &followupQueue{js: &captureStream{}, disp: dispatcher.NewDispatcher(dispatcher.NewFuncPublisher(func(string, []byte) {}), time.Minute), objects: memObjects{}}
	j := answer()
	j.Followup = nil
	if err := q.Enqueue(context.Background(), j); err == nil {
		t.Error("expected an error")
	}
	j = answer()
	j.Artifacts = j.Artifacts[:3]
	if err := q.Enqueue(context.Background(), j); err == nil {
		t.Error("an answer without _buildjob.json must fail")
	}
}

func TestRSASignAllowList(t *testing.T) {
	tests := []struct {
		name  string
		env   string
		flags []string
		want  map[string]string // project pattern -> joined packages
	}{
		{"built-in only", "", nil, map[string]string{"SUSE:SLFO:1.2": "kernel-*,*-kmp-*,grub2,shim,fwupd-efi"}},
		{"flag adds a project", "", []string{"home:*=mykernel"}, map[string]string{
			"SUSE:SLFO:1.2": "kernel-*,*-kmp-*,grub2,shim,fwupd-efi", "home:*": "mykernel"}},
		{"env rules separated by semicolon", "a=x;b=y", nil, map[string]string{
			"SUSE:SLFO:1.2": "kernel-*,*-kmp-*,grub2,shim,fwupd-efi", "a": "x", "b": "y"}},
		{"flag replaces env and built-in", "SUSE:SLFO:1.2=env", []string{"SUSE:SLFO:1.2=flag"}, map[string]string{"SUSE:SLFO:1.2": "flag"}},
		{"empty rule disables the built-in", "", []string{"SUSE:SLFO:1.2="}, map[string]string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BSGO_RSASIGN_ALLOW", tc.env)
			al, err := rsasignAllowList(tc.flags)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, e := range al.Entries() {
				got[e.Project] = strings.Join(e.Packages, ",")
			}
			if len(got) != len(tc.want) {
				t.Fatalf("entries %v, want %v", got, tc.want)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Errorf("%s = %q, want %q", k, got[k], v)
				}
			}
		})
	}
	if _, err := rsasignAllowList([]string{"no-equals-sign"}); err == nil {
		t.Error("a malformed rule must be an error")
	}
}

type fakeCerts struct {
	enabled bool
	err     error
	certErr error
}

func (f fakeCerts) Enabled(context.Context, string, string) (bool, error) { return f.enabled, f.err }
func (f fakeCerts) SSLCert(context.Context, string, string) ([]byte, string, error) {
	return []byte("PEM\n"), "fp", f.certErr
}

func TestJobSinkSSLCert(t *testing.T) {
	tests := []struct {
		name     string
		certs    certSource
		wantCert string
		wantErr  bool
	}{
		{"feature off: no certificate", nil, "", false},
		{"project with key", fakeCerts{enabled: true}, "PEM\n", false},
		{"project without key", fakeCerts{enabled: false}, "", false},
		{"policy error", fakeCerts{err: errors.New("db")}, "", true},
		{"certificate error", fakeCerts{enabled: true, certErr: errors.New("signd down")}, "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, disp, stream := newTestSink(t)
			if tc.certs != nil {
				s.certs = tc.certs
			}
			err := s.Emit(context.Background(), testSpec("j1", 50))
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr {
				if disp.Tracks("j1") || stream.published != 0 {
					t.Error("a job without its certificate must not be emitted")
				}
				return
			}
			for _, j := range disp.Queue().Snapshot() {
				if j.BuildInfo.SSLCert != tc.wantCert {
					t.Errorf("SSLCert = %q, want %q", j.BuildInfo.SSLCert, tc.wantCert)
				}
			}
		})
	}
}

// Without the feature the job is exactly the one jobFromSpec builds: the wire
// message carries no sslcert and no followup.
func TestJobSinkFeatureOffWireUnchanged(t *testing.T) {
	s, _, _ := newTestSink(t)
	job, err := jobFromSpec(testSpec("j1", 50), "bucket", time.Unix(0, 0), defaultVCPUs)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(job)
	if err := s.addSSLCert(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(job)
	if string(before) != string(after) {
		t.Errorf("job changed:\n%s\n%s", before, after)
	}
	for _, key := range []string{"sslcert", "followup"} {
		if strings.Contains(string(after), key) {
			t.Errorf("wire carries %s", key)
		}
	}
}
