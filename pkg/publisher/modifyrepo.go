package publisher

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/openSUSE/bsgo/pkg/updateinfo"
)

// ModifyRepoOptions parameters for modifyrepo_c execution.
type ModifyRepoOptions struct {
	InputFile   string
	RepodataDir string
	MDType      string
	Checksum    string
}

// ModifyRepoExecutor executes metadata modification operations on repomd.xml.
type ModifyRepoExecutor interface {
	Run(ctx context.Context, opts ModifyRepoOptions) error
}

// RealModifyRepoExecutor calls the modifyrepo_c binary.
type RealModifyRepoExecutor struct {
	BinPath string
}

// NewRealModifyRepoExecutor instantiates a real modifyrepo_c executor.
func NewRealModifyRepoExecutor() *RealModifyRepoExecutor {
	return &RealModifyRepoExecutor{
		BinPath: "modifyrepo_c",
	}
}

// Run executes modifyrepo_c with the provided options.
func (e *RealModifyRepoExecutor) Run(ctx context.Context, opts ModifyRepoOptions) error {
	args := []string{"--unique-md-filenames"}
	if opts.MDType != "" {
		args = append(args, "--mdtype="+opts.MDType)
	}
	if opts.Checksum != "" {
		args = append(args, "--checksum="+opts.Checksum)
	}
	args = append(args, opts.InputFile, opts.RepodataDir)

	// #nosec G204 -- modifyrepo_c binary path and arguments are parameterized by design
	cmd := exec.CommandContext(ctx, e.BinPath, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("modifyrepo_c failed: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

func checkFileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Enrichment is optional extra rpm-md metadata of a repository: errata for
// updateinfo.xml and an AppStream catalog.
type Enrichment struct {
	// ID names the temporary files; it defaults to "md".
	ID string
	// Updates are the <update> entries of repodata/updateinfo.xml; the
	// publisher strips the OBS internal fields (updateinfo.ForPublish).
	Updates []updateinfo.Update
	// Patchinfos are the patchinfo units whose frozen binaries are published
	// next to the current ones (OBS links them into :repo).
	Patchinfos []string
	// StateDigest condenses the updateinfo for the repository state hash
	// (patchinfo.StateDigest); empty when the repository has none.
	StateDigest   string
	AppStreamData []byte
	AppStreamPath string
}

func (e Enrichment) id() string {
	if e.ID == "" {
		return "md"
	}
	return e.ID
}

// Empty reports whether there is nothing to inject.
func (e Enrichment) Empty() bool {
	return len(e.Updates) == 0 && len(e.AppStreamData) == 0 && e.AppStreamPath == ""
}

// EnrichMetadata injects updateinfo and appstream metadata into repodata via modifyrepo_c.
func EnrichMetadata(ctx context.Context, executor ModifyRepoExecutor, repodataDir string, req Enrichment, workDir string) error {
	if executor == nil {
		return nil
	}

	if err := injectUpdateInfo(ctx, executor, repodataDir, req, workDir); err != nil {
		return err
	}

	if err := injectAppStream(ctx, executor, repodataDir, req, workDir); err != nil {
		return err
	}

	return nil
}

func injectUpdateInfo(ctx context.Context, executor ModifyRepoExecutor, repodataDir string, req Enrichment, workDir string) error {
	updates, _ := updateinfo.ForPublish(req.Updates)
	if len(updates) == 0 {
		return nil
	}
	xmlData := updateinfo.Marshal(updates)

	tmpFile := filepath.Join(workDir, fmt.Sprintf("updateinfo-%s.xml", req.id()))
	if err := os.WriteFile(tmpFile, xmlData, 0600); err != nil {
		return fmt.Errorf("failed writing tmp updateinfo: %w", err)
	}
	defer func() { _ = os.Remove(tmpFile) }()

	opts := ModifyRepoOptions{
		InputFile:   tmpFile,
		RepodataDir: repodataDir,
		MDType:      "updateinfo",
	}
	if err := executor.Run(ctx, opts); err != nil {
		return fmt.Errorf("failed injecting updateinfo: %w", err)
	}
	return nil
}

func injectAppStream(ctx context.Context, executor ModifyRepoExecutor, repodataDir string, req Enrichment, workDir string) error {
	var appStreamFile string

	if len(req.AppStreamData) > 0 {
		tmpFile := filepath.Join(workDir, fmt.Sprintf("appstream-%s.xml", req.id()))
		if err := os.WriteFile(tmpFile, req.AppStreamData, 0600); err != nil {
			return fmt.Errorf("failed writing tmp appstream: %w", err)
		}
		defer func() { _ = os.Remove(tmpFile) }()
		appStreamFile = tmpFile
	} else if req.AppStreamPath != "" && checkFileExists(req.AppStreamPath) {
		appStreamFile = req.AppStreamPath
	}

	if appStreamFile == "" {
		return nil
	}

	opts := ModifyRepoOptions{
		InputFile:   appStreamFile,
		RepodataDir: repodataDir,
		MDType:      "appstream",
	}
	if err := executor.Run(ctx, opts); err != nil {
		return fmt.Errorf("failed injecting appstream: %w", err)
	}
	return nil
}
