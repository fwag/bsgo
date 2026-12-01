package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/openSUSE/bsgo/pkg/constraints"
	"github.com/openSUSE/bsgo/pkg/manifest"
	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
	"github.com/openSUSE/bsgo/pkg/scheduler/checker"
)

func TestResourcesOf(t *testing.T) {
	tests := []struct {
		name    string
		in      manifest.ResourceLimits
		vcpus   int32
		mem     int64
		disk    int64
		timeout int32
		wantErr string
	}{
		{"defaults", manifest.ResourceLimits{}, 2, 4096, 20, 0, ""},
		{"manifest values", manifest.ResourceLimits{Memory: "32Gi", VCPUs: 16, Disk: "100Gi", Timeout: "8h"}, 16, 32768, 100, 28800, ""},
		{"mebibytes and plain numbers", manifest.ResourceLimits{Memory: "512Mi", Disk: "50", Timeout: "900"}, 2, 512, 50, 900, ""},
		{"decimal suffixes", manifest.ResourceLimits{Memory: "8G", Disk: "1T"}, 2, 8192, 1024, 0, ""},
		{"bad memory", manifest.ResourceLimits{Memory: "lots"}, 0, 0, 0, 0, "memory"},
		{"negative disk", manifest.ResourceLimits{Disk: "-5Gi"}, 0, 0, 0, 0, "disk"},
		{"bad timeout", manifest.ResourceLimits{Timeout: "soon"}, 0, 0, 0, 0, "timeout"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, err := resourcesOf(tc.in, defaultVCPUs)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err %v, want mention of %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if r.VCPUs != tc.vcpus || r.MemoryMB != tc.mem || r.DiskGB != tc.disk || r.TimeoutSeconds != tc.timeout {
				t.Errorf("got %+v", r)
			}
		})
	}
}

func TestJobFromSpec(t *testing.T) {
	spec := &checker.JobSpec{
		JobID: "j1", Project: "prj", Repo: "standard", Arch: "x86_64",
		Package: "systemd:mini", BasePackage: "systemd", Flavor: "mini",
		SourceURL: "https://git.example/systemd", SourceCommit: strings.Repeat("a", 40), RecipeFile: "systemd.spec",
		BuildType: "spec", Config: "Release: <CI_CNT>.<B_CNT>\n", Archpath: "x86_64:noarch",
		Release: "3.2", DistURL: "bsgo://prj/standard/aaaa-systemd:mini", Meta: "m", Priority: 77, LogIdleLimit: 600,
		GenBuildReqs: "gen1",
		Bdeps: []checker.Bdep{
			{Name: "glibc", Version: "2.38", Release: "1", Arch: "x86_64", SHA256: "s1", Preinstall: true,
				Source: checker.BdepSource{S3Key: "artifacts/prj/standard/x86_64/glibc/glibc-2.38-1.x86_64.rpm"}},
			{Name: "gcc", Epoch: "1", Version: "13", Release: "2", Arch: "x86_64", SHA256: "s2", NotMeta: true,
				Source: checker.BdepSource{URL: "https://mirror.example/repo/x86_64/gcc-13-2.x86_64.rpm"}},
		},
	}
	job, err := jobFromSpec(spec, "bucket", time.Unix(5, 0), defaultVCPUs)
	if err != nil {
		t.Fatal(err)
	}
	bi := job.BuildInfo
	if bi == nil || bi.ObsPackage != "systemd" || bi.Flavor != "mini" || bi.SourceCommit != spec.SourceCommit ||
		bi.Release != "3.2" || bi.Meta != "m" || bi.GenBuildReqs != "gen1" || bi.LogIdleLimit != 600 || bi.ArchPath != "x86_64:noarch" {
		t.Fatalf("buildinfo %+v", bi)
	}
	if job.Package != "systemd:mini" || job.Target != "standard" || job.Priority != 77 {
		t.Errorf("job %+v", job)
	}
	if job.Destination.S3Prefix != "artifacts/prj/standard/x86_64/systemd:mini/" || job.Destination.S3Bucket != "bucket" {
		t.Errorf("destination %+v", job.Destination)
	}
	if len(bi.Bdeps) != 2 || !bi.Bdeps[0].Preinstall || !bi.Bdeps[1].NotMeta || bi.Bdeps[1].Epoch != "1" {
		t.Errorf("bdeps %+v", bi.Bdeps)
	}
}

func TestJobFromSpecRejectsBadBdepSources(t *testing.T) {
	tests := map[string]checker.BdepSource{
		"neither":      {},
		"both":         {S3Key: "k", URL: "https://x/y.rpm"},
		"relative url": {URL: "x86_64/y.rpm"},
		"ftp":          {URL: "ftp://x/y.rpm"},
	}
	for name, src := range tests {
		t.Run(name, func(t *testing.T) {
			spec := &checker.JobSpec{Package: "p", Bdeps: []checker.Bdep{{Name: "b", Source: src}}}
			if _, err := jobFromSpec(spec, "b", time.Now(), defaultVCPUs); err == nil {
				t.Error("want an error")
			}
		})
	}
}

func TestJobFromSpecConstraints(t *testing.T) {
	tests := []struct {
		name      string
		in        constraints.Constraints
		wantNil   bool
		sandbox   []v1.SandboxConstraint
		mem, disk int64
		vcpus     int32
	}{
		{name: "none", wantNil: true, mem: 4096, disk: 20, vcpus: 2},
		{name: "sandbox only", in: constraints.Constraints{Sandbox: []constraints.Match{{Value: "kvm"}, {Value: "chroot", Exclude: true}}},
			sandbox: []v1.SandboxConstraint{{Value: "kvm"}, {Value: "chroot", Exclude: true}}, mem: 4096, disk: 20, vcpus: 2},
		{name: "raises resources", in: constraints.Constraints{Hardware: constraints.Hardware{MemoryMB: 8192.5, DiskMB: 30 * 1024, Processors: 8}},
			mem: 8193, disk: 30, vcpus: 8},
		{name: "never lowers resources", in: constraints.Constraints{Hardware: constraints.Hardware{MemoryMB: 1024, DiskMB: 1024, Processors: 1}},
			mem: 4096, disk: 20, vcpus: 2},
		{name: "jobs raises vcpus", in: constraints.Constraints{Hardware: constraints.Hardware{Jobs: 8}}, mem: 4096, disk: 20, vcpus: 8},
		{name: "jobs never lowers", in: constraints.Constraints{Hardware: constraints.Hardware{Jobs: 1}}, mem: 4096, disk: 20, vcpus: 2},
		{name: "jobs and processors take the larger", in: constraints.Constraints{Hardware: constraints.Hardware{Jobs: 8, Processors: 16}}, mem: 4096, disk: 20, vcpus: 16},
		{name: "memoryperjob scales with jobs", in: constraints.Constraints{Hardware: constraints.Hardware{Jobs: 8, MemoryPerJobMB: 2048}}, mem: 16384, disk: 20, vcpus: 8},
		{name: "memoryperjob uses default vcpus", in: constraints.Constraints{Hardware: constraints.Hardware{MemoryPerJobMB: 3000}}, mem: 6000, disk: 20, vcpus: 2},
		{name: "memoryperjob below memory", in: constraints.Constraints{Hardware: constraints.Hardware{MemoryPerJobMB: 100}}, mem: 4096, disk: 20, vcpus: 2},
		{name: "disk rounds up", in: constraints.Constraints{Hardware: constraints.Hardware{DiskMB: 21*1024 + 1}}, mem: 4096, disk: 22, vcpus: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			spec := &checker.JobSpec{Constraints: tc.in}
			job, err := jobFromSpec(spec, "b", time.Unix(1, 0), defaultVCPUs)
			if err != nil {
				t.Fatal(err)
			}
			if (job.Constraints == nil) != tc.wantNil {
				t.Fatalf("constraints = %+v", job.Constraints)
			}
			if job.Constraints != nil && !reflect.DeepEqual(job.Constraints.Sandbox, tc.sandbox) {
				t.Errorf("sandbox = %+v", job.Constraints.Sandbox)
			}
			r := job.Resources
			if r.MemoryMB != tc.mem || r.DiskGB != tc.disk || r.VCPUs != tc.vcpus {
				t.Errorf("resources = %+v", r)
			}
		})
	}
}

const webkitConstraints = `<constraints>
  <hardware><physicalmemory><size unit="G">15</size></physicalmemory></hardware>
  <overwrite>
    <conditions><arch>aarch64</arch></conditions>
    <hardware><physicalmemory><size unit="G">20</size></physicalmemory></hardware>
  </overwrite>
  <overwrite>
    <conditions><package>webkit2gtk3:small</package></conditions>
    <hardware><physicalmemory><size unit="G">6</size></physicalmemory></hardware>
  </overwrite>
</constraints>`

func TestJobFromSpecPhysicalMemory(t *testing.T) {
	tests := []struct {
		name string
		xml  string
		arch string
		pkg  string
		lim  manifest.ResourceLimits
		mem  int64
	}{
		{name: "physicalmemory only", xml: webkitConstraints, arch: "x86_64", pkg: "webkit2gtk3:a", mem: 15 * 1024},
		{name: "arch overwrite", xml: webkitConstraints, arch: "aarch64", pkg: "webkit2gtk3:a", mem: 20 * 1024},
		{name: "flavor overwrite lowers", xml: webkitConstraints, arch: "x86_64", pkg: "webkit2gtk3:small", mem: 6 * 1024},
		{name: "no match keeps default", xml: `<constraints><hardware><cpu><flag>avx</flag></cpu></hardware></constraints>`, arch: "x86_64", pkg: "p", mem: 4096},
		{name: "memory larger than physicalmemory",
			xml:  `<constraints><hardware><memory><size unit="G">20</size></memory><physicalmemory><size unit="G">15</size></physicalmemory></hardware></constraints>`,
			arch: "x86_64", pkg: "p", mem: 20 * 1024},
		{name: "physicalmemory larger than memory",
			xml:  `<constraints><hardware><memory><size unit="G">10</size></memory><physicalmemory><size unit="G">15</size></physicalmemory></hardware></constraints>`,
			arch: "x86_64", pkg: "p", mem: 15 * 1024},
		{name: "resources higher win", xml: webkitConstraints, arch: "x86_64", pkg: "webkit2gtk3:a",
			lim: manifest.ResourceLimits{Memory: "24Gi"}, mem: 24 * 1024},
		{name: "resources lower are raised", xml: webkitConstraints, arch: "x86_64", pkg: "webkit2gtk3:a",
			lim: manifest.ResourceLimits{Memory: "8Gi"}, mem: 15 * 1024},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, err := constraints.Resolve(constraints.Sources{XML: []byte(tc.xml), Arch: tc.arch, Package: tc.pkg})
			if err != nil {
				t.Fatal(err)
			}
			job, err := jobFromSpec(&checker.JobSpec{Constraints: c, Resources: tc.lim}, "b", time.Unix(1, 0), defaultVCPUs)
			if err != nil {
				t.Fatal(err)
			}
			if job.Resources.MemoryMB != tc.mem {
				t.Errorf("memory = %d, want %d", job.Resources.MemoryMB, tc.mem)
			}
		})
	}
}

func TestJobFromSpecVCPUs(t *testing.T) {
	tests := []struct {
		name    string
		lim     manifest.ResourceLimits
		hw      constraints.Hardware
		defVCPU int32
		want    int32
	}{
		{name: "default flag applies", defVCPU: 8, want: 8},
		{name: "explicit vcpus not raised by default", lim: manifest.ResourceLimits{VCPUs: 4}, defVCPU: 8, want: 4},
		{name: "explicit vcpus not lowered by jobs", lim: manifest.ResourceLimits{VCPUs: 16}, hw: constraints.Hardware{Jobs: 8}, defVCPU: 2, want: 16},
		{name: "jobs above default flag", hw: constraints.Hardware{Jobs: 12}, defVCPU: 8, want: 12},
		{name: "default flag above jobs", hw: constraints.Hardware{Jobs: 4}, defVCPU: 8, want: 8},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			spec := &checker.JobSpec{Constraints: constraints.Constraints{Hardware: tc.hw}, Resources: tc.lim}
			job, err := jobFromSpec(spec, "b", time.Unix(1, 0), tc.defVCPU)
			if err != nil {
				t.Fatal(err)
			}
			if job.Resources.VCPUs != tc.want {
				t.Errorf("vcpus = %d, want %d", job.Resources.VCPUs, tc.want)
			}
		})
	}
}
