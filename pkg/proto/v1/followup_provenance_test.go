package v1

import (
	"reflect"
	"testing"
	"time"
)

func TestFollowupProvenance(t *testing.T) {
	phase1 := &BuildJob{
		JobID: "j", Project: "P", Package: "k", Target: "T", Architecture: "A",
		Source:    SourceSpec{GitURL: "https://git/k"},
		Resources: ResourceRequirements{SandboxType: "kvm"},
		BuildInfo: &BuildInfo{SourceCommit: "abc", Bdeps: []Bdep{{Name: "gcc", Version: "1", Release: "2", Arch: "x86_64", SHA256: "dd", Source: BdepSource{S3Key: "r/gcc.rpm"}}}},
	}
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	first := GenerateSLSAProvenance(phase1, []ChrootRPM{{Filename: "old.rpm", SHA256: "01"}}, "w1", start, start.Add(time.Hour))
	firstCopy := *first

	followup := *phase1
	followup.Followup = &Followup{File: "pesign-repackage.spec", Step: 1, Inputs: []FollowupInput{
		{Filename: "k.cpio.rsasign.sig", S3Key: "stage/k.sig", SHA256: "ee"},
	}}
	done := start.Add(2 * time.Hour)
	got := FollowupProvenance(first, &followup, []ChrootRPM{{Filename: "new.rpm", SHA256: "02"}}, done)

	if len(got.Subject) != 1 || got.Subject[0].Name != "new.rpm" || got.Subject[0].Digest["sha256"] != "02" {
		t.Errorf("subjects = %+v", got.Subject)
	}
	fu, _ := got.Predicate.BuildDefinition.InternalParameters["followup"].(map[string]any)
	if fu["file"] != "pesign-repackage.spec" || fu["step"] != 1 {
		t.Errorf("internalParameters.followup = %v", fu)
	}
	if got.Predicate.BuildDefinition.InternalParameters["sandbox_type"] != "kvm" {
		t.Error("the other internal parameters of the first phase must stay")
	}
	deps := got.Predicate.BuildDefinition.ResolvedDependencies
	if len(deps) != 2 || deps[0].Name != "gcc-1-2.x86_64.rpm" || deps[1].Name != "k.cpio.rsasign.sig" || deps[1].URI != "s3://stage/k.sig" {
		t.Errorf("dependencies = %+v", deps)
	}
	md := got.Predicate.RunDetails.Metadata
	if md.StartedOn != "2026-12-01T10:00:00Z" || md.FinishedOn != "2026-12-01T12:00:00Z" || md.InvocationID != "j" {
		t.Errorf("metadata = %+v", md)
	}
	if got.Predicate.RunDetails.Builder != first.Predicate.RunDetails.Builder {
		t.Error("the builder of the first phase is kept")
	}
	if !reflect.DeepEqual(*first, firstCopy) {
		t.Error("the first-phase statement was modified")
	}
}
