package main

import (
	"fmt"
	"math"
	"net/url"
	"time"

	"github.com/openSUSE/bsgo/pkg/constraints"
	"github.com/openSUSE/bsgo/pkg/manifest"
	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
	"github.com/openSUSE/bsgo/pkg/scheduler/buildrepo"
	"github.com/openSUSE/bsgo/pkg/scheduler/checker"
)

// Resource defaults for packages that declare none. defaultVCPUs is the
// default of --default-vcpus.
const (
	defaultVCPUs    = 2
	defaultMemoryMB = 4096
	defaultDiskGB   = 20
)

// jobFromSpec maps the checker's JobSpec onto the wire job. The worker builds
// hermetically from BuildInfo and ignores the legacy fields. vcpus is the
// request of a job whose package states none (--default-vcpus).
func jobFromSpec(spec *checker.JobSpec, bucket string, now time.Time, vcpus int32) (*v1.BuildJob, error) {
	res, err := resourcesOf(spec.Resources, vcpus)
	if err != nil {
		return nil, fmt.Errorf("resources of %s: %w", spec.Package, err)
	}
	jc := jobConstraints(spec.Constraints)
	foldConstraints(&res, jc)
	bdeps := make([]v1.Bdep, 0, len(spec.Bdeps))
	for _, b := range spec.Bdeps {
		bd, err := bdepOf(b)
		if err != nil {
			return nil, fmt.Errorf("bdep %s of %s: %w", b.Name, spec.Package, err)
		}
		bdeps = append(bdeps, bd)
	}
	prpa := buildrepo.Prpa{Project: spec.Project, Repo: spec.Repo, Arch: spec.Arch}
	return &v1.BuildJob{
		JobID:        spec.JobID,
		Project:      spec.Project,
		Package:      spec.Package,
		Target:       spec.Repo,
		Architecture: spec.Arch,
		Priority:     spec.Priority,
		Reason:       spec.Explain,
		BuildType:    spec.BuildType,
		BuildEngine:  "build",
		Source: v1.SourceSpec{
			GitURL: spec.SourceURL, Branch: spec.Branch, CommitSHA: spec.SourceCommit, RecipePath: spec.RecipeFile,
		},
		BuildInfo: &v1.BuildInfo{
			Config: spec.Config, Bdeps: bdeps, ArchPath: spec.Archpath,
			Release: spec.Release, DistURL: spec.DistURL,
			Flavor: spec.Flavor, ObsPackage: spec.BasePackage,
			SourceCommit: spec.SourceCommit, Meta: spec.Meta, LogIdleLimit: spec.LogIdleLimit,
			GenBuildReqs: spec.GenBuildReqs,
		},
		Resources:     res,
		Constraints:   jc,
		Destination:   v1.ArtifactDestination{S3Bucket: bucket, S3Prefix: buildrepo.ArtifactPrefix(prpa, spec.Package)},
		CreatedAtUnix: now.Unix(),
	}, nil
}

// jobConstraints maps the merged constraints onto the wire message; nil when
// no constraint is dispatch relevant. MemoryMB is the larger of <memory> and
// <physicalmemory>: in OBS a worker instance runs one job, so physicalmemory
// reserves that much RAM, which here means the job's memory request must be at
// least that (workers run several jobs). Jobs (<jobs>) and MemoryPerJobMB
// are carried to foldConstraints, which turns them into vCPU and memory
// requests.
func jobConstraints(c constraints.Constraints) *v1.JobConstraints {
	jc := &v1.JobConstraints{
		MemoryMB:   int64(math.Ceil(max(c.Hardware.MemoryMB, c.Hardware.PhysicalMemoryMB))),
		DiskMB:     int64(math.Ceil(c.Hardware.DiskMB)),
		Processors: clampInt32(c.Hardware.Processors),
		Jobs:       clampInt32(c.Hardware.Jobs),

		MemoryPerJobMB: int64(math.Ceil(c.Hardware.MemoryPerJobMB)),
	}
	for _, s := range c.Sandbox {
		jc.Sandbox = append(jc.Sandbox, v1.SandboxConstraint{Value: s.Value, Exclude: s.Exclude})
	}
	if len(jc.Sandbox) == 0 && jc.MemoryMB == 0 && jc.DiskMB == 0 && jc.Processors == 0 &&
		jc.Jobs == 0 && jc.MemoryPerJobMB == 0 {
		return nil
	}
	return jc
}

func clampInt32(n int) int32 {
	if n > math.MaxInt32 {
		return math.MaxInt32
	}
	if n < 0 {
		return 0
	}
	return int32(n)
}

// foldConstraints raises the resource request to what the constraints demand,
// so the dispatcher matches workers by capacity and the VM is sized for it.
// Precedence: the effective memory is the maximum of the explicit resources
// (or the default when none is set), <memory> and <physicalmemory>; explicit
// resources are never lowered by constraints.
//
// <jobs> is the OBS "worker instance has at least N jobs" constraint: a worker
// instance there runs one build with --jobs equal to its jobs, here the build
// gets as many jobs as granted vCPUs, so the constraint becomes a request of N
// vCPUs and the dispatcher only picks workers that can grant them.
// <memoryperjob> becomes a memory request of memoryperjob times the granted
// vCPUs (OBS: times the jobs of the worker).
func foldConstraints(res *v1.ResourceRequirements, jc *v1.JobConstraints) {
	if jc == nil {
		return
	}
	res.MemoryMB = max(res.MemoryMB, jc.MemoryMB)
	res.DiskGB = max(res.DiskGB, (jc.DiskMB+1023)/1024)
	res.VCPUs = max(res.VCPUs, jc.Processors, jc.Jobs)
	res.MemoryMB = max(res.MemoryMB, jc.MemoryPerJobMB*int64(res.VCPUs))
}

func bdepOf(b checker.Bdep) (v1.Bdep, error) {
	src := v1.BdepSource{S3Key: b.Source.S3Key, URL: b.Source.URL}
	if (src.S3Key == "") == (src.URL == "") {
		return v1.Bdep{}, fmt.Errorf("need exactly one of s3 key and url")
	}
	if src.URL != "" {
		u, err := url.Parse(src.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return v1.Bdep{}, fmt.Errorf("url %q is not an absolute http(s) url", src.URL)
		}
	}
	return v1.Bdep{
		Name: b.Name, Epoch: b.Epoch, Version: b.Version, Release: b.Release, Arch: b.Arch,
		SHA256: b.SHA256, Size: b.Size, Source: src,
		Preinstall: b.Preinstall, VMInstall: b.VMInstall, RunScripts: b.RunScripts, NotMeta: b.NotMeta,
	}, nil
}

// resourcesOf converts the manifest's resource limits ("32Gi", "100Gi", "8h");
// defaultVCPUs is the request when the manifest sets none.
func resourcesOf(l manifest.ResourceLimits, defaultVCPUs int32) (v1.ResourceRequirements, error) {
	r := v1.ResourceRequirements{VCPUs: defaultVCPUs, MemoryMB: defaultMemoryMB, DiskGB: defaultDiskGB}
	if l.VCPUs > 0 {
		r.VCPUs = int32(min(l.VCPUs, 1<<20))
	}
	if l.Memory != "" {
		mb, err := manifest.ParseQuantity(l.Memory, 1)
		if err != nil {
			return r, fmt.Errorf("memory: %w", err)
		}
		r.MemoryMB = mb
	}
	if l.Disk != "" {
		gb, err := manifest.ParseQuantity(l.Disk, 1<<10)
		if err != nil {
			return r, fmt.Errorf("disk: %w", err)
		}
		r.DiskGB = gb
	}
	if l.Timeout != "" {
		secs, err := manifest.ParseTimeoutSeconds(l.Timeout)
		if err != nil {
			return r, fmt.Errorf("timeout: %w", err)
		}
		r.TimeoutSeconds = secs
	}
	return r, nil
}
