package patchinfo_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/patchinfo"
)

func read(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestParseRealFiles(t *testing.T) {
	tests := []struct {
		file                   string
		incident, category     string
		rating, packager       string
		packages               []string
		issues                 int
		reboot, message, split bool
	}{
		{"open-vm-tools-158.xml", "158", "security", "important", "kallan", []string{"open-vm-tools"}, 3, false, false, true},
		{"poppler-flavors-42.xml", "42", "security", "important", "pgajdos",
			[]string{"poppler", "poppler:qt5", "poppler:qt6"}, 2, false, false, true},
		{"message.xml", "116", "security", "important", "ateixeira", []string{"mariadb"}, 5, false, true, true},
		{"livepatch-reboot.xml", "12", "recommended", "important", "nstange",
			[]string{"kernel-livepatch-SLE16_Update_1", "kernel-livepatch-SLE16-RT_Update_1"}, 0, true, false, true},
	}
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) {
			p, err := patchinfo.Parse(read(t, tc.file))
			if err != nil {
				t.Fatal(err)
			}
			if p.Incident != tc.incident || p.Category != tc.category || p.Rating != tc.rating || p.Packager != tc.packager {
				t.Errorf("got incident=%q category=%q rating=%q packager=%q", p.Incident, p.Category, p.Rating, p.Packager)
			}
			if strings.Join(p.Packages, ",") != strings.Join(tc.packages, ",") {
				t.Errorf("packages %v, want %v", p.Packages, tc.packages)
			}
			if len(p.Issues) != tc.issues {
				t.Errorf("%d issues, want %d", len(p.Issues), tc.issues)
			}
			if (p.RebootNeeded != nil) != tc.reboot || (p.Message != "") != tc.message || (p.SeperateBuildArch != nil) != tc.split {
				t.Errorf("flags reboot=%v message=%q split=%v", p.RebootNeeded != nil, p.Message, p.SeperateBuildArch != nil)
			}
		})
	}
}

func TestParseKeepsIssueTitles(t *testing.T) {
	p, err := patchinfo.Parse(read(t, "open-vm-tools-158.xml"))
	if err != nil {
		t.Fatal(err)
	}
	got := p.Issues[0]
	if got.Tracker != "cve" || got.ID != "2025-41244" || !strings.HasPrefix(got.Title, "VUL-0: CVE-2025-41244") {
		t.Errorf("issue %+v", got)
	}
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		name, xml, want string
	}{
		{"not xml", "no xml here", "parsing _patchinfo"},
		{"wrong root", "<other/>", "parsing _patchinfo"},
		{"unknown element", "<patchinfo><bogus/></patchinfo>", "unknown element <bogus>"},
		{"bad category", "<patchinfo><category>nice</category></patchinfo>", `invalid category "nice"`},
		{"dot name", "<patchinfo><name>.hidden</name></patchinfo>", "must not start with a dot"},
		{"slash name", "<patchinfo><name>a/b</name></patchinfo>", "is illegal"},
		{"bad release target", `<patchinfo><releasetarget project="a b"/></patchinfo>`, "invalid releasetarget project"},
		{"bad release repository", `<patchinfo><releasetarget project="a:b" repository="x y"/></patchinfo>`, "invalid releasetarget repository"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := patchinfo.Parse([]byte(tc.xml))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestParseAcceptsEveryCategory(t *testing.T) {
	for _, c := range patchinfo.Categories {
		if _, err := patchinfo.Parse([]byte("<patchinfo><category>" + c + "</category></patchinfo>")); err != nil {
			t.Errorf("category %s: %v", c, err)
		}
	}
}
