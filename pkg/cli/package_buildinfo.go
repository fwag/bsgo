package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
	"github.com/openSUSE/bsgo/pkg/storage"
	"github.com/openSUSE/bsgo/pkg/storage/s3"
	"github.com/spf13/cobra"
)

// jobRecordReader reads the objects of the job record in the object store
// (jobs/<job-id>/..., written by the worker for every finished job).
type jobRecordReader interface {
	ReadObject(ctx context.Context, s3Key string) ([]byte, error)
}

// openJobRecords connects the object store from S3_ENDPOINT and S3_BUCKET. It
// is a variable so that tests supply an in-memory reader.
var openJobRecords = func(ctx context.Context) (jobRecordReader, error) {
	return s3.NewS3Storage(ctx, envOr("S3_ENDPOINT", "http://localhost:3900"), "garage", envOr("S3_BUCKET", "bsgo-artifacts"), "", "")
}

// BuildInfoBdep is one build dependency of a job, in install order.
type BuildInfoBdep struct {
	NEVRA       string `json:"nevra"`
	Origin      string `json:"origin"`
	SHA256      string `json:"sha256,omitempty"`
	Preinstall  bool   `json:"preinstall,omitempty"`
	VMInstall   bool   `json:"vminstall,omitempty"`
	RunScripts  bool   `json:"runscripts,omitempty"`
	NoInstall   bool   `json:"noinstall,omitempty"`
	InstallOnly bool   `json:"installonly,omitempty"`
}

// PackageBuildInfo is the machine contract of `bsgo package buildinfo --json`.
type PackageBuildInfo struct {
	Project      string                  `json:"project"`
	Package      string                  `json:"package"`
	Flavor       string                  `json:"flavor,omitempty"`
	Repo         string                  `json:"repo,omitempty"`
	Arch         string                  `json:"arch"`
	JobID        string                  `json:"job_id"`
	State        string                  `json:"state,omitempty"`
	GitURL       string                  `json:"git_url"`
	Branch       string                  `json:"branch,omitempty"`
	SourceCommit string                  `json:"source_commit"`
	Recipe       string                  `json:"recipe"`
	Versrel      string                  `json:"versrel,omitempty"`
	Release      string                  `json:"release,omitempty"`
	Meta         string                  `json:"meta,omitempty"`
	ConfigSHA256 string                  `json:"config_sha256,omitempty"`
	DistURL      string                  `json:"disturl,omitempty"`
	ArchPath     string                  `json:"archpath,omitempty"`
	BuildType    string                  `json:"build_type,omitempty"`
	BuildEngine  string                  `json:"build_engine,omitempty"`
	Followup     string                  `json:"followup,omitempty"`
	CreatedAt    string                  `json:"created_at,omitempty"`
	Resources    v1.ResourceRequirements `json:"resources"`
	Bdeps        []BuildInfoBdep         `json:"bdeps"`
}

func newPackageBuildinfoCmd(store storage.Store, opts *OutputOptions) *cobra.Command {
	var repo, arch, jobID string
	cmd := &cobra.Command{
		Use:   "buildinfo <project>/<package>[:<flavor>]",
		Short: "Show what the last job of a package was built with (osc buildinfo)",
		Long: `Show what the current or last job of a package was built with, like
"osc buildinfo <project> <package> <repository> <arch>" but for the job that ran:
job id, source commit and recipe, version-release, build config hash, resources
and every build dependency (name-epoch:version-release.arch, where it came from
-- the build repository or the bootstrap URL -- and its preinstall, vminstall,
runscripts, noinstall and installonly flags), in install order.

The data is the BuildJob the worker stores for every finished job under
jobs/<job-id>/_buildjob.json in the object store (S3_ENDPOINT, S3_BUCKET). The
job is the one in the build state of the unit for --repo and --arch (omit them
when the unit is built in one place), or --job. Jobs that ran before the worker
stored the record have none: the command says so; rebuild the package
(bsgo package trigger) to get one.

--json prints one deterministic document on stdout without ANSI escapes;
errors go to stderr.`,
		Example: `  bsgo package buildinfo SUSE:SLFO:1.2/7zip --repo standard --arch x86_64
  bsgo package buildinfo SUSE:SLFO:1.2/python-base:python313 --repo standard --arch x86_64 --json
  bsgo package buildinfo SUSE:SLFO:1.2/7zip --job 32acad94-92b0-5e73-93f4-bfa59c3454ba`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ref, err := parsePackageRef(args[0])
			if err != nil {
				return err
			}
			records, err := openJobRecords(cmd.Context())
			if err != nil {
				return fmt.Errorf("failed connecting to the object store: %w", err)
			}
			info, err := loadBuildInfo(cmd.Context(), store, records, ref, repo, arch, jobID)
			if err != nil {
				return err
			}
			return Render(cmd.OutOrStdout(), formatBuildInfo(info), info, info.JobID, *opts)
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "Repository (build target) of the unit; optional when it is built in one place")
	cmd.Flags().StringVar(&arch, "arch", "", "Architecture of the unit; optional when it is built in one place")
	cmd.Flags().StringVar(&jobID, "job", "", "Show this job instead of the unit's current or last job")
	return cmd
}

func loadBuildInfo(ctx context.Context, store storage.Store, records jobRecordReader, ref packageRef, repo, arch, jobID string) (*PackageBuildInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var st *storage.PackageBuildState
	if jobID == "" {
		var err error
		if st, err = resolveUnitState(ctx, store, ref, repo, arch); err != nil {
			return nil, err
		}
		if jobID, err = unitJobID(st, ref); err != nil {
			return nil, err
		}
	}
	raw, err := records.ReadObject(ctx, "jobs/"+jobID+"/_buildjob.json")
	if err != nil {
		return nil, fmt.Errorf("no stored job for %s: it ran before workers stored job records, or its record is gone; rebuild the package to get one (%w)", jobID, err)
	}
	var job v1.BuildJob
	if err := json.Unmarshal(raw, &job); err != nil {
		return nil, fmt.Errorf("stored job %s is not valid: %w", jobID, err)
	}
	return buildInfoOf(&job, st), nil
}

func buildInfoOf(job *v1.BuildJob, st *storage.PackageBuildState) *PackageBuildInfo {
	info := &PackageBuildInfo{
		Project: job.Project, Package: job.Package, Arch: job.Architecture, Repo: job.Target, JobID: job.JobID,
		GitURL: job.Source.GitURL, Branch: job.Source.Branch, SourceCommit: job.Source.CommitSHA, Recipe: job.Source.RecipePath,
		BuildType: job.BuildType, BuildEngine: job.BuildEngine, Resources: job.Resources, Bdeps: []BuildInfoBdep{},
	}
	if job.CreatedAtUnix > 0 {
		info.CreatedAt = time.Unix(job.CreatedAtUnix, 0).UTC().Format("2006-01-02T15:04:05Z")
	}
	if job.Followup != nil {
		info.Followup = fmt.Sprintf("%s (step %d)", job.Followup.File, job.Followup.Step)
	}
	if bi := job.BuildInfo; bi != nil {
		sum := sha256.Sum256([]byte(bi.Config))
		info.Flavor, info.Release, info.Meta, info.DistURL, info.ArchPath = bi.Flavor, bi.Release, bi.Meta, bi.DistURL, bi.ArchPath
		info.ConfigSHA256 = hex.EncodeToString(sum[:])
		if info.SourceCommit == "" {
			info.SourceCommit = bi.SourceCommit
		}
		for _, b := range bi.Bdeps {
			info.Bdeps = append(info.Bdeps, buildInfoBdep(b))
		}
	}
	if st != nil && st.JobID == job.JobID {
		info.State, info.Versrel = st.State, st.Versrel
	}
	return info
}

func buildInfoBdep(b v1.Bdep) BuildInfoBdep {
	nevra := b.Name + "-" + b.Version + "-" + b.Release + "." + b.Arch
	if b.Epoch != "" && b.Epoch != "0" {
		nevra = b.Name + "-" + b.Epoch + ":" + b.Version + "-" + b.Release + "." + b.Arch
	}
	origin := "repo:" + b.Source.S3Key
	if b.Source.URL != "" {
		origin = "url:" + b.Source.URL
	}
	return BuildInfoBdep{
		NEVRA: nevra, Origin: origin, SHA256: b.SHA256, Preinstall: b.Preinstall, VMInstall: b.VMInstall,
		RunScripts: b.RunScripts, NoInstall: b.NoInstall, InstallOnly: b.InstallOnly,
	}
}

func formatBuildInfo(i *PackageBuildInfo) string {
	var sb strings.Builder
	unit := i.Package
	if i.Flavor != "" {
		unit += ":" + i.Flavor
	}
	rows := [][2]string{
		{"package", i.Project + "/" + unit}, {"repo/arch", i.Repo + "/" + i.Arch}, {"job", i.JobID},
		{"state", i.State}, {"source", i.GitURL}, {"branch", i.Branch}, {"commit", i.SourceCommit}, {"recipe", i.Recipe},
		{"versrel", i.Versrel}, {"release", i.Release}, {"meta", i.Meta}, {"config sha256", i.ConfigSHA256},
		{"disturl", i.DistURL}, {"archpath", i.ArchPath}, {"build type", i.BuildType}, {"build engine", i.BuildEngine},
		{"follow-up", i.Followup}, {"created", i.CreatedAt},
		{"resources", fmt.Sprintf("%d vcpus, %d MB memory, %d GB disk, timeout %ds, sandbox %s",
			i.Resources.VCPUs, i.Resources.MemoryMB, i.Resources.DiskGB, i.Resources.TimeoutSeconds, i.Resources.SandboxType)},
	}
	for _, r := range rows {
		if r[1] != "" {
			fmt.Fprintf(&sb, "%-14s %s\n", r[0]+":", r[1])
		}
	}
	fmt.Fprintf(&sb, "bdeps (%d):\n", len(i.Bdeps))
	for _, b := range i.Bdeps {
		fmt.Fprintf(&sb, "  %s  %s%s\n", b.NEVRA, b.Origin, bdepFlags(b))
	}
	return strings.TrimRight(sb.String(), "\n")
}

func bdepFlags(b BuildInfoBdep) string {
	var flags []string
	for _, f := range []struct {
		on   bool
		name string
	}{{b.Preinstall, "preinstall"}, {b.VMInstall, "vminstall"}, {b.RunScripts, "runscripts"}, {b.NoInstall, "noinstall"}, {b.InstallOnly, "installonly"}} {
		if f.on {
			flags = append(flags, f.name)
		}
	}
	if len(flags) == 0 {
		return ""
	}
	return "  [" + strings.Join(flags, " ") + "]"
}
