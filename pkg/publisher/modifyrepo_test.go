package publisher_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/publisher"
	"github.com/openSUSE/bsgo/pkg/updateinfo"
)

// captureModify records the metadata type and the content of its input.
type captureModify struct {
	types []string
	data  map[string]string
}

func (m *captureModify) Run(_ context.Context, opts publisher.ModifyRepoOptions) error {
	raw, err := os.ReadFile(opts.InputFile)
	if err != nil {
		return err
	}
	if m.data == nil {
		m.data = map[string]string{}
	}
	m.types = append(m.types, opts.MDType)
	m.data[opts.MDType] = string(raw)
	return nil
}

func TestEnrichMetadataInjectsPublishableUpdateinfo(t *testing.T) {
	keep := updateinfo.Update{
		From: "kallan", Status: "stable", Type: "security", Version: "1", ID: "158", Title: "Security update of open-vm-tools",
		Severity: "important", Release: "SUSE SLFO 1.2", Issued: &updateinfo.Date{Date: "1759754324"},
		References:   []updateinfo.Reference{{Href: "https://www.suse.com/security/cve/CVE-2025-41244.html", ID: "CVE-2025-41244", Title: "CVE-2025-41244", Type: "cve"}},
		Packages:     []updateinfo.Package{{Name: "open-vm-tools", Epoch: "0", Version: "13.0.5", Release: "1", Arch: "x86_64", Src: "x86_64/o.rpm", Filename: "o.rpm", EmbargoDate: "2030-01-01", SupportState: "l3"}},
		PatchInfoRef: "SUSE:SLFO:1.2/patchinfo.1", BlockedInProduct: "yes",
	}
	internal := keep
	internal.ID, internal.Type = "999", updateinfo.TypeInternal
	mr := &captureModify{}
	enr := publisher.Enrichment{Updates: []updateinfo.Update{keep, internal}}
	if err := publisher.EnrichMetadata(context.Background(), mr, t.TempDir(), enr, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	got := mr.data["updateinfo"]
	for _, want := range []string{"<id>158</id>", `id="CVE-2025-41244"`, `<package name="open-vm-tools" epoch="0"`, `src="x86_64/o.rpm"`} {
		if !strings.Contains(got, want) {
			t.Errorf("updateinfo lacks %q:\n%s", want, got)
		}
	}
	for _, bad := range []string{"patchinforef", "blocked_in_product", "embargo_date", "supportstatus", "<id>999</id>"} {
		if strings.Contains(got, bad) {
			t.Errorf("updateinfo must not contain %q:\n%s", bad, got)
		}
	}
	if _, err := updateinfo.Unmarshal([]byte(got)); err != nil {
		t.Errorf("not well-formed: %v", err)
	}
}

func TestEnrichMetadataSkipsEmptyUpdateinfo(t *testing.T) {
	mr := &captureModify{}
	internal := updateinfo.Update{ID: "1", Type: updateinfo.TypeInternal}
	if err := publisher.EnrichMetadata(context.Background(), mr, t.TempDir(), publisher.Enrichment{Updates: []updateinfo.Update{internal}}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if len(mr.types) != 0 {
		t.Errorf("modifyrepo ran for %v, want nothing", mr.types)
	}
}

func TestRealModifyRepoExecution(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	repoDir := filepath.Join(tmpDir, "repo")
	_ = os.MkdirAll(repoDir, 0755)

	// 1. Initialize repo with createrepo_c
	cr := publisher.NewRealCreateRepoExecutor()
	if err := cr.Run(ctx, publisher.CreateRepoOptions{Dir: repoDir, OutputDir: repoDir}); err != nil {
		t.Fatalf("createrepo_c failed: %v", err)
	}

	repodataDir := filepath.Join(repoDir, "repodata")
	mr := publisher.NewRealModifyRepoExecutor()

	// 2. Generate and inject updateinfo.xml
	updateinfoData := updateinfo.Marshal([]updateinfo.Update{{
		From: "bsgo", Status: "stable", Type: "recommended", Version: "1", ID: "BSGO-2026-TEST", Title: "Test Advisory", Severity: "low",
		Issued:      &updateinfo.Date{Date: "1731412800"},
		Description: "Test advisory injection",
		Packages:    []updateinfo.Package{{Name: "test-pkg", Epoch: "0", Version: "1.0", Release: "1", Arch: "x86_64", Filename: "test-pkg-1.0-1.x86_64.rpm"}},
	}})
	updateinfoFile := filepath.Join(tmpDir, "updateinfo.xml")
	if err := os.WriteFile(updateinfoFile, updateinfoData, 0644); err != nil {
		t.Fatalf("failed writing updateinfo file: %v", err)
	}

	if err := mr.Run(ctx, publisher.ModifyRepoOptions{
		InputFile:   updateinfoFile,
		RepodataDir: repodataDir,
		MDType:      "updateinfo",
	}); err != nil {
		t.Fatalf("modifyrepo_c updateinfo failed: %v", err)
	}

	// 3. Inject mock appstream.xml
	appstreamData := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<components origin="bsgo" version="0.14">
  <component type="desktop-application">
    <id>org.opensuse.bsgo</id>
    <name>BSGO</name>
    <summary>Build Service Go</summary>
  </component>
</components>`)
	appstreamFile := filepath.Join(tmpDir, "appstream.xml")
	if err := os.WriteFile(appstreamFile, appstreamData, 0644); err != nil {
		t.Fatalf("failed writing appstream file: %v", err)
	}

	if err := mr.Run(ctx, publisher.ModifyRepoOptions{
		InputFile:   appstreamFile,
		RepodataDir: repodataDir,
		MDType:      "appstream",
	}); err != nil {
		t.Fatalf("modifyrepo_c appstream failed: %v", err)
	}

	// 4. Verify repomd.xml contains both updateinfo and appstream data sections
	repomdContent, err := os.ReadFile(filepath.Join(repodataDir, "repomd.xml"))
	if err != nil {
		t.Fatalf("failed reading repomd.xml: %v", err)
	}
	repomdStr := string(repomdContent)
	if !strings.Contains(repomdStr, `type="updateinfo"`) {
		t.Errorf("repomd.xml does not contain type=\"updateinfo\"")
	}
	if !strings.Contains(repomdStr, `type="appstream"`) {
		t.Errorf("repomd.xml does not contain type=\"appstream\"")
	}
}
