package v1

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// An ordinary job must serialize exactly as before the follow-up fields
// existed: they are omitted when unset (plan 07, flag off = same wire).
func TestFollowupFieldsOmittedWhenUnset(t *testing.T) {
	data, err := json.Marshal(&BuildJob{JobID: "j", BuildInfo: &BuildInfo{Config: "c"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"followup", "sslcert"} {
		if strings.Contains(string(data), `"`+key+`"`) {
			t.Errorf("unset %s is serialized: %s", key, data)
		}
	}
}

func TestFollowupRoundTrip(t *testing.T) {
	job := &BuildJob{
		JobID:     "j",
		BuildInfo: &BuildInfo{Config: "c", SSLCert: "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"},
		Followup: &Followup{
			File: "pesign-repackage.spec", Step: 1,
			Inputs: []FollowupInput{
				{Filename: "pesign-repackage.spec", S3Key: "artifacts/p/r/a/u/followup-j/pesign-repackage.spec", SHA256: "ab", Size: 10},
				{Filename: "k.cpio.rsasign.sig", S3Key: "artifacts/p/r/a/u/followup-j/k.cpio.rsasign.sig", SHA256: "cd", Size: 20},
			},
			LogKey: "artifacts/p/r/a/u/followup-j/build.log", ProvenanceKey: "artifacts/p/r/a/u/followup-j/_slsa_provenance.json",
		},
	}
	data, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	var got BuildJob
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(&got, job) {
		t.Fatalf("round trip changed the job:\n got %+v\nwant %+v", got.Followup, job.Followup)
	}
	for _, key := range []string{`"followup"`, `"file"`, `"step"`, `"inputs"`, `"log_key"`, `"provenance_key"`, `"sslcert"`} {
		if !strings.Contains(string(data), key) {
			t.Errorf("wire format lacks %s: %s", key, data)
		}
	}
}
