package patchinfo_test

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openSUSE/bsgo/pkg/patchinfo"
	"github.com/openSUSE/bsgo/pkg/updateinfo"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// issued is 2025-10-06 12:38:44 UTC, the timestamp in the name of the
// open-vm-tools patchinfo directory.
var issued = time.Date(2025, 10, 6, 12, 38, 44, 0, time.UTC)

func params() patchinfo.Params {
	return patchinfo.Params{Project: "SUSE:SLFO:1.2", Repo: "standard", Package: "patchinfo.20251006123844251143.90520734224245", Issued: issued}
}

func openVMToolsBinaries() []patchinfo.Binary {
	rel := "160000.1.1"
	return []patchinfo.Binary{
		{Name: "open-vm-tools", Version: "13.0.5", Release: rel, Arch: "x86_64", Filename: "open-vm-tools-13.0.5-" + rel + ".x86_64.rpm"},
		{Name: "open-vm-tools-desktop", Version: "13.0.5", Release: rel, Arch: "x86_64", Filename: "open-vm-tools-desktop-13.0.5-" + rel + ".x86_64.rpm"},
		{Name: "open-vm-tools", Version: "13.0.5", Release: rel, Arch: "src", Filename: "open-vm-tools-13.0.5-" + rel + ".src.rpm"},
	}
}

// TestRenderGolden compares the update of incident 158 with a hand-checked
// updateinfo.xml: attribute and element order of BSXML.pm $updateinfo, id =
// incident, from = packager, release "SUSE SLFO 1.2", issued = build time,
// references with the SUSE tracker URLs, src = "<arch>/<file>", epoch "0".
func TestRenderGolden(t *testing.T) {
	p, err := patchinfo.Parse(read(t, "open-vm-tools-158.xml"))
	if err != nil {
		t.Fatal(err)
	}
	got := patchinfo.Render(p, openVMToolsBinaries(), params())
	golden := filepath.Join("testdata", "open-vm-tools-158.updateinfo.xml")
	if *update {
		if err := os.WriteFile(golden, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("updateinfo differs from %s:\n%s", golden, got)
	}
}

func TestUpdateFields(t *testing.T) {
	tests := []struct {
		name   string
		xml    string
		mutate func(*patchinfo.Params)
		check  func(*testing.T, updateinfo.Update)
	}{
		{"retracted and version", `<patchinfo incident="7" version="3"><retracted/></patchinfo>`, nil, func(t *testing.T, u updateinfo.Update) {
			if u.Status != "retracted" || u.Version != "3" || u.ID != "7" {
				t.Errorf("%+v", u)
			}
		}},
		{"defaults", `<patchinfo incident="7"/>`, nil, func(t *testing.T, u updateinfo.Update) {
			if u.Status != "stable" || u.Version != "1" || u.PatchInfoRef != "SUSE:SLFO:1.2/"+params().Package {
				t.Errorf("%+v", u)
			}
		}},
		{"unnumbered id", `<patchinfo/>`, func(p *patchinfo.Params) { p.Package = "pi" }, func(t *testing.T, u updateinfo.Update) {
			if u.ID != "SUSE_SLFO_1.2__pi" {
				t.Errorf("id %q", u.ID)
			}
		}},
		{"unnumbered id cut to 100", `<patchinfo/>`, func(p *patchinfo.Params) { p.Package = strings.Repeat("x", 120) }, func(t *testing.T, u updateinfo.Update) {
			if len(u.ID) != 48+3+49 || !strings.Contains(u.ID, "...") {
				t.Errorf("id %q (%d)", u.ID, len(u.ID))
			}
		}},
		{"release of a named repository", `<patchinfo incident="1"/>`, func(p *patchinfo.Params) { p.Repo = "openSUSE_Tumbleweed_standard" }, func(t *testing.T, u updateinfo.Update) {
			if u.Release != "openSUSE Tumbleweed" {
				t.Errorf("release %q", u.Release)
			}
		}},
		{"blocked in product", `<patchinfo incident="1"><blocked_in_product>yes</blocked_in_product></patchinfo>`, nil, func(t *testing.T, u updateinfo.Update) {
			if u.BlockedInProduct != "yes" {
				t.Errorf("%+v", u)
			}
		}},
		{"flags and embargo on every package", `<patchinfo incident="1"><reboot_needed/><relogin_needed/><zypp_restart_needed/><embargo_date>2026-01-02 03:04</embargo_date></patchinfo>`,
			nil, func(t *testing.T, u updateinfo.Update) {
				pk := u.Packages[0]
				if pk.Reboot != "True" || pk.Relogin != "True" || pk.Restart != "True" || pk.EmbargoDate != "2026-01-02 03:04" {
					t.Errorf("%+v", pk)
				}
			}},
		{"references", `<patchinfo incident="1">
<issue tracker="cve" id="cve-2025-1">  </issue><issue tracker="cve" id="2025-2">t</issue>
<issue tracker="bnc" id="">x</issue><issue tracker="nope" id="9">x</issue><issue tracker="jsc" id="PED-1"/>
</patchinfo>`, nil, func(t *testing.T, u updateinfo.Update) {
			want := []updateinfo.Reference{
				{Href: "https://www.suse.com/security/cve/CVE-2025-1.html", ID: "CVE-2025-1", Title: "  ", Type: "cve"},
				{Href: "https://www.suse.com/security/cve/CVE-2025-2.html", ID: "CVE-2025-2", Title: "t", Type: "cve"},
				{Href: "https://jira.suse.com/browse/PED-1", ID: "PED-1", Title: "https://jira.suse.com/browse/PED-1", Type: "jira"},
			}
			if len(u.References) != len(want) {
				t.Fatalf("references %+v", u.References)
			}
			for i := range want {
				if u.References[i] != want[i] {
					t.Errorf("reference %d: %+v, want %+v", i, u.References[i], want[i])
				}
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := patchinfo.Parse([]byte(tc.xml))
			if err != nil {
				t.Fatal(err)
			}
			par := params()
			if tc.mutate != nil {
				tc.mutate(&par)
			}
			tc.check(t, patchinfo.Update(p, openVMToolsBinaries(), par))
		})
	}
}

func TestRenderNoUpdateinfoIsEmpty(t *testing.T) {
	p, err := patchinfo.Parse([]byte(`<patchinfo incident="1"><category>no_updateinfo</category></patchinfo>`))
	if err != nil {
		t.Fatal(err)
	}
	got := string(patchinfo.Render(p, openVMToolsBinaries(), params()))
	if !strings.HasSuffix(got, "<updates/>\n") {
		t.Errorf("got %q", got)
	}
}

func TestReleaseName(t *testing.T) {
	tests := []struct{ project, repo, want string }{
		{"SUSE:SLFO:1.2", "standard", "SUSE SLFO 1.2"},
		{"home:me", "openSUSE_Tumbleweed", "openSUSE Tumbleweed"},
		{"p", "x_standard", "x"},
		{"a::b", "standard", "a b"},
	}
	for _, tc := range tests {
		if got := patchinfo.ReleaseName(tc.project, tc.repo); got != tc.want {
			t.Errorf("ReleaseName(%q, %q) = %q, want %q", tc.project, tc.repo, got, tc.want)
		}
	}
}
