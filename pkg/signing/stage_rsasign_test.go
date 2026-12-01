package signing

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/openSUSE/bsgo/internal/cpio"
	"github.com/openSUSE/bsgo/pkg/scheduler/indexer"
	"github.com/openSUSE/bsgo/pkg/signer"
)

const stagingPrefix = "artifacts/SUSE:SLFO:1.2/standard/x86_64/kernel-source:kernel-kvmsmall/followup-j1/"

func rsasignJob(t *testing.T, objs memObjects, archive []byte) Job {
	t.Helper()
	objs[stagingPrefix+"kernel-kvmsmall.cpio.rsasign"] = archive
	objs[stagingPrefix+"pesign-repackage.spec"] = []byte("spec")
	return Job{
		JobID: "j1", Project: "p", Package: "kernel-source:kernel-kvmsmall", Target: "standard", Architecture: "x86_64",
		Mode: ModeRSASign, Followup: &Followup{File: "pesign-repackage.spec", Step: 1},
		Artifacts: []indexer.Artifact{
			{Filename: "kernel-kvmsmall.cpio.rsasign", S3Key: stagingPrefix + "kernel-kvmsmall.cpio.rsasign", SHA256: hexSum(archive), Size: int64(len(archive))},
			{Filename: "pesign-repackage.spec", S3Key: stagingPrefix + "pesign-repackage.spec", SHA256: hexSum([]byte("spec"))},
			{Filename: "kernel-kvmsmall-6.12.rpm", S3Key: stagingPrefix + "kernel-kvmsmall-6.12.rpm", SHA256: "unsigned"},
		},
	}
}

// rsasignStage is a stage whose test signer holds the key of project "p"
// (rsasignJob sets it) and that allows kernel-* there.
func rsasignStage(t *testing.T, objs memObjects) *Stage {
	t.Helper()
	sg := newSigner(t, signer.Config{})
	allow, err := ParseAllowList("p=kernel-*")
	if err != nil {
		t.Fatal(err)
	}
	return &Stage{
		Keys: sg, Raw: sg, Certs: sg, Allow: allow, Objects: objs, TempRoot: t.TempDir(),
		Attempts: 3, Backoff: time.Millisecond, Sleep: func(context.Context, time.Duration) {},
	}
}

func TestStageRSASignSignsArchivesAndAddsCertificate(t *testing.T) {
	ctx := context.Background()
	objs := memObjects{}
	files := []testEntry{regular("lib/modules/a.ko", "module a"), regular("boot/vmlinuz", "image")}
	j := rsasignJob(t, objs, buildArchive(t, files...))
	st := rsasignStage(t, objs)

	answer := st.Process(ctx, j)
	if answer.Error != "" {
		t.Fatalf("answer error: %s", answer.Error)
	}
	if answer.Mode != ModeRSASign || answer.Followup == nil || answer.Followup.File != "pesign-repackage.spec" || answer.Followup.Step != 1 {
		t.Fatalf("answer lost mode or follow-up: %+v", answer)
	}
	byName := map[string]indexer.Artifact{}
	for _, a := range answer.Artifacts {
		byName[a.Filename] = a
	}
	for _, want := range []string{"kernel-kvmsmall.cpio.rsasign", "pesign-repackage.spec", "kernel-kvmsmall-6.12.rpm"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("input artifact %s dropped from the answer", want)
		}
	}
	if byName["kernel-kvmsmall-6.12.rpm"].SHA256 != "unsigned" {
		t.Error("rsasign mode touched an RPM")
	}

	sigArt, ok := byName["kernel-kvmsmall.cpio.rsasign.sig"]
	if !ok || sigArt.S3Key != stagingPrefix+"kernel-kvmsmall.cpio.rsasign.sig" || sigArt.SHA256 != hexSum(objs[sigArt.S3Key]) {
		t.Fatalf("signature archive artifact: %+v", sigArt)
	}
	certArt, ok := byName[ProjectCert]
	if !ok || certArt.S3Key != stagingPrefix+ProjectCert {
		t.Fatalf("certificate artifact: %+v", certArt)
	}

	// The signatures verify with the key of the uploaded certificate.
	block, _ := pem.Decode(objs[certArt.S3Key])
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	pub := cert.PublicKey.(*rsa.PublicKey)
	r := cpio.NewReader(bytes.NewReader(objs[sigArt.S3Key]))
	for _, f := range files {
		h, err := r.Next()
		if err != nil || h.Name != f.name+".sig" {
			t.Fatalf("Next = %v, %v", h, err)
		}
		sig, _ := io.ReadAll(r)
		d := sha256.Sum256([]byte(f.data))
		if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, d[:], sig); err != nil {
			t.Fatalf("%s: %v", f.name, err)
		}
	}
}

func TestStageRSASignIsIdempotent(t *testing.T) {
	ctx := context.Background()
	objs := memObjects{}
	j := rsasignJob(t, objs, buildArchive(t, regular("a.ko", "x")))
	st := rsasignStage(t, objs)

	first := st.Process(ctx, j)
	snapshot := map[string]string{}
	for k, v := range objs {
		snapshot[k] = hexSum(v)
	}
	second := st.Process(ctx, j)
	if first.Error != "" || second.Error != "" {
		t.Fatalf("errors: %q %q", first.Error, second.Error)
	}
	for k, v := range objs {
		if snapshot[k] != hexSum(v) {
			t.Errorf("object %s changed on the second run", k)
		}
	}
	a, _ := Encode(first)
	b, _ := Encode(second)
	if !bytes.Equal(a, b) {
		t.Errorf("answers differ:\n%s\n%s", a, b)
	}
}

func TestStageRSASignFailures(t *testing.T) {
	good := buildArchive(t, regular("a.ko", "x"))
	tests := []struct {
		name    string
		mutate  func(j *Job, objs memObjects, st *Stage)
		wantErr string
		refused bool
	}{
		{"package not on the allow-list", func(j *Job, _ memObjects, _ *Stage) { j.Package = "systemd" }, "not allowed", false},
		{"project not on the allow-list", func(j *Job, _ memObjects, st *Stage) {
			st.Allow, _ = ParseAllowList("other=kernel-*")
		}, "not allowed", false},
		{"no allow-list configured", func(_ *Job, _ memObjects, st *Stage) { st.Allow = nil }, "no allow-list", false},
		{"no certificate source", func(_ *Job, _ memObjects, st *Stage) { st.Certs = nil }, "no allow-list", false},
		{"worker sha256 mismatch", func(j *Job, _ memObjects, _ *Stage) { j.Artifacts[0].SHA256 = "00" }, "worker reported", false},
		{"archive missing from storage", func(_ *Job, objs memObjects, _ *Stage) { delete(objs, stagingPrefix+"kernel-kvmsmall.cpio.rsasign") }, "downloading", false},
		{"no archive in the job", func(j *Job, _ memObjects, _ *Stage) { j.Artifacts = j.Artifacts[1:] }, "no .cpio.rsasign", false},
		{"unsafe archive name", func(j *Job, _ memObjects, _ *Stage) { j.Artifacts[0].Filename = "../x.cpio.rsasign" }, "unsafe", false},
		{"deny-list refusal", func(j *Job, objs memObjects, _ *Stage) {
			bad := buildArchive(t, regular("a.ko", "DSSEv1 3 abc"))
			objs[j.Artifacts[0].S3Key] = bad
			j.Artifacts[0].SHA256 = hexSum(bad)
		}, "DSSE", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objs := memObjects{}
			j := rsasignJob(t, objs, good)
			st := rsasignStage(t, objs)
			sleeps := 0
			st.Sleep = func(context.Context, time.Duration) { sleeps++ }
			tt.mutate(&j, objs, st)
			before := len(objs)

			answer := st.Process(context.Background(), j)
			if !strings.Contains(answer.Error, tt.wantErr) {
				t.Fatalf("answer error %q does not contain %q", answer.Error, tt.wantErr)
			}
			if len(objs) != before {
				t.Errorf("a failed job uploaded %d objects", len(objs)-before)
			}
			permanent := tt.refused || strings.Contains(tt.wantErr, "not allowed")
			if permanent && sleeps != 0 {
				t.Errorf("permanent failure was retried %d times", sleeps)
			}
		})
	}
}

func TestStageRSASignSignerFailureRetries(t *testing.T) {
	objs := memObjects{}
	j := rsasignJob(t, objs, buildArchive(t, regular("a.ko", "x")))
	st := rsasignStage(t, objs)
	st.Raw = failingRaw{}
	sleeps := 0
	st.Sleep = func(context.Context, time.Duration) { sleeps++ }
	answer := st.Process(context.Background(), j)
	if !strings.Contains(answer.Error, "signd down") || sleeps != 2 {
		t.Fatalf("error %q after %d sleeps, want signd down after 2", answer.Error, sleeps)
	}
}

type failingRaw struct{}

func (failingRaw) SignRaw(context.Context, string, string, string, []byte) ([]byte, string, error) {
	return nil, "", errors.New("signd down")
}

func TestFollowupFile(t *testing.T) {
	art := func(names ...string) []indexer.Artifact {
		var out []indexer.Artifact
		for _, n := range names {
			out = append(out, indexer.Artifact{Filename: n})
		}
		return out
	}
	tests := []struct {
		name string
		arts []indexer.Artifact
		want string
		ok   bool
	}{
		{"rsasign and spec", art("k.cpio.rsasign", "pesign-repackage.spec", "x.rpm"), "pesign-repackage.spec", true},
		{"first spec by name", art("z.spec", "k.cpio.rsasign", "a.spec"), "a.spec", true},
		{"dsc counts like bs_signer", art("k.cpio.rsasign", "p.dsc"), "p.dsc", true},
		{"rsasign without recipe", art("k.cpio.rsasign", "x.rpm"), "", false},
		{"recipe without rsasign", art("pesign-repackage.spec", "x.rpm"), "", false},
		{"plain rpms", art("x.rpm"), "", false},
		{"no artifacts", nil, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := FollowupFile(tt.arts)
			if got != tt.want || ok != tt.ok {
				t.Fatalf("FollowupFile = %q, %v; want %q, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestDecodeModes(t *testing.T) {
	base := `{"job_id":"j","project":"p","package":"k","target":"t","architecture":"a"`
	tests := []struct {
		name, json string
		ok         bool
	}{
		{"rpm mode", base + `}`, true},
		{"rsasign with follow-up", base + `,"mode":"rsasign","followup":{"file":"x.spec","step":1}}`, true},
		{"rsasign without follow-up", base + `,"mode":"rsasign"}`, false},
		{"rsasign without file", base + `,"mode":"rsasign","followup":{"step":1}}`, false},
		{"rsasign step zero", base + `,"mode":"rsasign","followup":{"file":"x.spec","step":0}}`, false},
		{"unknown mode", base + `,"mode":"magic"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Decode([]byte(tt.json))
			if (err == nil) != tt.ok {
				t.Fatalf("err = %v, want ok=%v", err, tt.ok)
			}
			if err != nil && !errors.Is(err, ErrMalformed) {
				t.Fatalf("err = %v, want ErrMalformed", err)
			}
		})
	}
}
