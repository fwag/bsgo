package jobstatus_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/scheduler/indexer"
	"github.com/openSUSE/bsgo/pkg/scheduler/jobstatus"
	"github.com/openSUSE/bsgo/pkg/signing"
	"github.com/openSUSE/bsgo/pkg/storage"
)

type fakeFollowups struct {
	err   error
	calls []signing.Job
}

func (f *fakeFollowups) Enqueue(_ context.Context, j signing.Job) error {
	f.calls = append(f.calls, j)
	return f.err
}

func allowFoo(t *testing.T) *signing.AllowList { return allowRule(t, "p=foo*") }

func allowRule(t *testing.T, rule string) *signing.AllowList {
	t.Helper()
	a, err := signing.ParseAllowList(rule)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// succeededRSASign is a first-phase result of a unit with an rsasign archive.
func succeededRSASign(pkg string, step int) string {
	stepField := ""
	if step > 0 {
		stepField = fmt.Sprintf(`,"followup_step":%d`, step)
	}
	return `{"job_id":"job-1","project":"p","package":"` + pkg + `","target":"std","architecture":"x86_64","phase":"SUCCEEDED","meta":"m1","source_commit":"c1"` + stepField +
		`,"artifacts":[{"filename":"k.rpm","s3_key":"s/k.rpm","sha256":"aa"},{"filename":"k.cpio.rsasign","s3_key":"s/k.cpio.rsasign","sha256":"bb"},` +
		`{"filename":"pesign-repackage.spec","s3_key":"s/pesign-repackage.spec","sha256":"cc"},{"filename":"bininfo.json","s3_key":"s/bininfo.json","sha256":"dd"}]}`
}

func TestSucceededWithRSASign(t *testing.T) {
	tests := []struct {
		name        string
		msg         string
		sign        fakeSigning
		noFollowups bool
		allow       bool
		wantState   string
		wantDetails string
		wantMode    string
		wantStep    int
		wantInteg   int
	}{
		{"allowed unit is signed for a follow-up", succeededRSASign("foo:mini", 0), fakeSigning{enabled: true}, false, true,
			storage.StateSigning, "", signing.ModeRSASign, 1, 0},
		{"a follow-up that again has rsasign is step 2", succeededRSASign("foo:mini", 1), fakeSigning{enabled: true}, false, true,
			storage.StateSigning, "", signing.ModeRSASign, 2, 0},
		{"step limit fails the job", succeededRSASign("foo:mini", 3), fakeSigning{enabled: true}, false, true,
			storage.StateFailed, "maximum followup steps reached", "", 0, 0},
		{"package not allowed: integrated as built through RPM signing", succeededRSASign("foo:mini", 0), fakeSigning{enabled: true}, false, true,
			storage.StateSigning, "rsasign: not allowed for foo:mini", signing.ModeRPM, 0, 0},
		{"not allowed and no signing: integrated, with the reason", succeededRSASign("foo:mini", 0), fakeSigning{}, false, true,
			storage.StateSucceeded, "rsasign: not allowed for foo:mini", "", 0, 1},
		{"project without key: integrated as built", succeededRSASign("foo:mini", 0), fakeSigning{enabled: false}, false, true,
			storage.StateSucceeded, "rsasign: p has no signing key", "", 0, 1},
		{"key lookup error fails the job", succeededRSASign("foo:mini", 0), fakeSigning{enabledErr: errors.New("db down")}, false, true,
			storage.StateFailed, "signing failed: db down", "", 0, 0},
		{"flag off: as built, no note", succeededRSASign("foo:mini", 0), fakeSigning{enabled: true}, true, true,
			storage.StateSigning, "", signing.ModeRPM, 0, 0},
		{"no allow-list: as built, no note", succeededRSASign("foo:mini", 0), fakeSigning{enabled: true}, false, false,
			storage.StateSigning, "", signing.ModeRPM, 0, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, integ, dirty := newScheduledStore(t)
			sign := tc.sign
			h := &jobstatus.Handler{Store: store, Integrator: integ, Dirty: dirty, Signing: &sign}
			if tc.allow {
				h.Allow = allowFoo(t)
				if strings.Contains(tc.wantDetails, "not allowed") {
					h.Allow = allowRule(t, "p=baz*")
				}
			}
			if !tc.noFollowups {
				h.Followups = &fakeFollowups{}
			}
			if err := h.Handle(context.Background(), []byte(tc.msg)); err != nil {
				t.Fatal(err)
			}
			got := rowOf(t, store)
			if got.State != tc.wantState || got.Details != tc.wantDetails {
				t.Errorf("row %s %q, want %s %q", got.State, got.Details, tc.wantState, tc.wantDetails)
			}
			if len(integ.calls) != tc.wantInteg {
				t.Errorf("integrations %d, want %d", len(integ.calls), tc.wantInteg)
			}
			if tc.wantState == storage.StateSigning {
				if len(sign.requests) != 1 {
					t.Fatalf("%d signing requests", len(sign.requests))
				}
				r := sign.requests[0]
				if r.Mode != tc.wantMode {
					t.Errorf("mode %q, want %q", r.Mode, tc.wantMode)
				}
				if tc.wantStep > 0 && (r.Followup == nil || r.Followup.File != "pesign-repackage.spec" || r.Followup.Step != tc.wantStep) {
					t.Errorf("follow-up %+v, want step %d of pesign-repackage.spec", r.Followup, tc.wantStep)
				}
				if tc.wantStep == 0 && r.Followup != nil {
					t.Errorf("unexpected follow-up %+v", r.Followup)
				}
			}
		})
	}
}

// With the feature off, a result with rsasign archives goes the same way as
// before the feature existed: the request is the same as for any other job.
func TestFlagOffRequestUnchanged(t *testing.T) {
	store, integ, dirty := newScheduledStore(t)
	sign := &fakeSigning{enabled: true}
	h := &jobstatus.Handler{Store: store, Integrator: integ, Dirty: dirty, Signing: sign}
	if err := h.Handle(context.Background(), []byte(succeededRSASign("foo:mini", 0))); err != nil {
		t.Fatal(err)
	}
	r := sign.requests[0]
	if r.Mode != signing.ModeRPM || r.Followup != nil {
		t.Errorf("request %+v differs from an ordinary signing request", r)
	}
	enc, err := signing.Encode(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"mode"`, `"followup"`} {
		if strings.Contains(string(enc), key) {
			t.Errorf("wire message carries %s: %s", key, enc)
		}
	}
}

func rsasignAnswer(t *testing.T, step int) []byte {
	t.Helper()
	return signedMessage(t, func(j *signing.Job) {
		j.Mode = signing.ModeRSASign
		j.Followup = &signing.Followup{File: "pesign-repackage.spec", Step: step}
		j.Artifacts = []indexer.Artifact{{Filename: "k.cpio.rsasign.sig", S3Key: "s/k.cpio.rsasign.sig", SHA256: "ss"}}
	})
}

func TestHandleSignedFollowup(t *testing.T) {
	tests := []struct {
		name        string
		startState  string
		jobID       string
		enqueueErr  error
		noFollowups bool
		step        int
		wantState   string
		wantDetails string
		wantEnqueue int
		wantDirty   int
	}{
		{"answer starts the follow-up", storage.StateSigning, "job-1", nil, false, 1,
			storage.StateScheduled, "followup 1/3: pesign-repackage.spec", 1, 0},
		{"step 3", storage.StateSigning, "job-1", nil, false, 3,
			storage.StateScheduled, "followup 3/3: pesign-repackage.spec", 1, 0},
		{"step beyond the limit fails", storage.StateSigning, "job-1", nil, false, 4,
			storage.StateFailed, "maximum followup steps reached", 0, 1},
		{"enqueue failure fails the job", storage.StateSigning, "job-1", errors.New("no _buildjob.json"), false, 1,
			storage.StateFailed, "followup failed: no _buildjob.json", 1, 1},
		{"feature switched off meanwhile fails the job", storage.StateSigning, "job-1", nil, true, 1,
			storage.StateFailed, "followup: not enabled on this server", 0, 1},
		{"superseded job is dropped", storage.StateSigning, "other", nil, false, 1,
			storage.StateSigning, "", 0, 0},
		{"redelivery after the follow-up started is dropped", storage.StateBuilding, "job-1", nil, false, 1,
			storage.StateBuilding, "", 0, 0},
		{"redelivery once scheduled is dropped", storage.StateScheduled, "job-1", nil, false, 1,
			storage.StateScheduled, "", 0, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, integ, dirty := newScheduledStore(t)
			row := rowOf(t, store)
			row.State = tc.startState
			if err := store.UpsertBuildState(context.Background(), row); err != nil {
				t.Fatal(err)
			}
			fu := &fakeFollowups{err: tc.enqueueErr}
			h := &jobstatus.Handler{Store: store, Integrator: integ, Dirty: dirty, Signing: &fakeSigning{}, Allow: allowFoo(t)}
			if !tc.noFollowups {
				h.Followups = fu
			}
			msg := rsasignAnswer(t, tc.step)
			if tc.jobID != "job-1" {
				msg = signedMessage(t, func(j *signing.Job) {
					j.JobID = tc.jobID
					j.Mode = signing.ModeRSASign
					j.Followup = &signing.Followup{File: "pesign-repackage.spec", Step: tc.step}
				})
			}
			if err := h.HandleSigned(context.Background(), msg); err != nil {
				t.Fatal(err)
			}
			got := rowOf(t, store)
			if got.State != tc.wantState || got.Details != tc.wantDetails {
				t.Errorf("row %s %q, want %s %q", got.State, got.Details, tc.wantState, tc.wantDetails)
			}
			if len(fu.calls) != tc.wantEnqueue || len(dirty.prpas) != tc.wantDirty || len(integ.calls) != 0 {
				t.Errorf("enqueued %d, dirty %d, integrated %d; want %d, %d, 0", len(fu.calls), len(dirty.prpas), len(integ.calls), tc.wantEnqueue, tc.wantDirty)
			}
			if len(fu.calls) == 1 && (fu.calls[0].JobID != "job-1" || fu.calls[0].Artifacts[0].Filename != "k.cpio.rsasign.sig") {
				t.Errorf("enqueued %+v", fu.calls[0])
			}
		})
	}
}

// A signing failure of an rsasign job fails the unit like any other.
func TestHandleSignedFollowupSigningError(t *testing.T) {
	store, integ, dirty := newScheduledStore(t)
	row := rowOf(t, store)
	row.State = storage.StateSigning
	if err := store.UpsertBuildState(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	fu := &fakeFollowups{}
	h := &jobstatus.Handler{Store: store, Integrator: integ, Dirty: dirty, Signing: &fakeSigning{}, Allow: allowFoo(t), Followups: fu}
	msg := signedMessage(t, func(j *signing.Job) {
		j.Mode = signing.ModeRSASign
		j.Followup = &signing.Followup{File: "pesign-repackage.spec", Step: 1}
		j.Error = "rsasign: not allowed"
	})
	if err := h.HandleSigned(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	got := rowOf(t, store)
	if got.State != storage.StateFailed || got.Details != "signing failed: rsasign: not allowed" || len(fu.calls) != 0 || len(integ.calls) != 0 {
		t.Errorf("row %s %q, enqueued %d", got.State, got.Details, len(fu.calls))
	}
}

// The follow-up's results (no rsasign) take the normal path: RPM signing, then
// integration.
func TestFollowupResultsTakeNormalPath(t *testing.T) {
	store, integ, dirty := newScheduledStore(t)
	sign := &fakeSigning{enabled: true}
	h := &jobstatus.Handler{Store: store, Integrator: integ, Dirty: dirty, Signing: sign, Allow: allowFoo(t), Followups: &fakeFollowups{}}
	msg := `{"job_id":"job-1","project":"p","package":"foo:mini","target":"std","architecture":"x86_64","phase":"SUCCEEDED","followup_step":1,` +
		`"artifacts":[{"filename":"k.rpm","s3_key":"u/k.rpm","sha256":"aa"},{"filename":"bininfo.json","s3_key":"u/bininfo.json","sha256":"bb"}]}`
	if err := h.Handle(context.Background(), []byte(msg)); err != nil {
		t.Fatal(err)
	}
	got := rowOf(t, store)
	if got.State != storage.StateSigning || len(sign.requests) != 1 || sign.requests[0].Mode != signing.ModeRPM {
		t.Errorf("row %s, requests %+v", got.State, sign.requests)
	}
}
