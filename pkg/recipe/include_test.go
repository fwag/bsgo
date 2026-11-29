package recipe_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/recipe"
)

func TestFileIncluder(t *testing.T) {
	big := strings.Repeat("x", recipe.MaxIncludeSize+1)
	edge := strings.Repeat("x", recipe.MaxIncludeSize)
	tests := []struct {
		name  string
		files map[string][]byte
		ask   string
		want  string
		ok    bool
	}{
		{"plain", map[string][]byte{"common.inc": []byte("A")}, "common.inc", "A", true},
		{"sourcedir prefix stripped", map[string][]byte{"common.inc": []byte("A")}, "%{_sourcedir}/common.inc", "A", true},
		{"absolute path stripped", map[string][]byte{"common.inc": []byte("A")}, "/usr/src/packages/SOURCES/common.inc", "A", true},
		{"missing", map[string][]byte{"other": []byte("A")}, "common.inc", "", false},
		{"too large", map[string][]byte{"common.inc": []byte(big)}, "common.inc", "", false},
		{"exactly at the limit", map[string][]byte{"common.inc": []byte(edge)}, "common.inc", edge, true},
		{"service file maps", map[string][]byte{"_service": []byte("<services/>"), "_service:extract:common.inc": []byte("S")}, "common.inc", "S", true},
		{"service name ignored without _service", map[string][]byte{"_service:extract:common.inc": []byte("S")}, "common.inc", "", false},
		{"service mapping needs the suffix name", map[string][]byte{"_service": []byte("x"), "_service:a:b.inc": []byte("S")}, "common.inc", "", false},
		{"_service itself", map[string][]byte{"_service": []byte("svc")}, "_service", "svc", true},
		{"mapped file replaces plain file", map[string][]byte{"_service": []byte("x"), "c.inc": []byte("old"), "_service:a:c.inc": []byte("new")}, "c.inc", "new", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := recipe.FileIncluder(tt.files)(tt.ask)
			if got != tt.want || ok != tt.ok {
				t.Errorf("got (%.20q, %v), want (%.20q, %v)", got, ok, tt.want, tt.ok)
			}
		})
	}
}

// qemuSpec follows the SLFO qemu package: the spice build requirements sit
// behind a bcond that only the included common.inc defines.
const qemuSpec = `Name: qemu
Version: 9
%include %{_sourcedir}/common.inc
BuildRequires: glib2-devel
%if 0%{with spice}
BuildRequires: pkgconfig(spice-protocol)
BuildRequires: pkgconfig(spice-server)
%endif
%if 0%{?with_xen}
BuildRequires: xen-devel
%endif
`

const qemuCommon = "%bcond_without spice\n%define with_xen 1\n"

func TestParseSpecInclude(t *testing.T) {
	files := map[string][]byte{"qemu.spec": []byte(qemuSpec), "common.inc": []byte(qemuCommon)}
	tests := []struct {
		name string
		opt  recipe.Options
		want []string
	}{
		{"with include", recipe.Options{Include: recipe.FileIncluder(files)},
			[]string{"glib2-devel", "pkgconfig(spice-protocol)", "pkgconfig(spice-server)", "xen-devel"}},
		{"without callback", recipe.Options{}, []string{"glib2-devel"}},
		{"file missing", recipe.Options{Include: recipe.FileIncluder(map[string][]byte{})}, []string{"glib2-devel"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info, err := recipe.Parse(testConfig(t, ""), "qemu.spec", files["qemu.spec"], tt.opt)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(info.Deps, tt.want) {
				t.Errorf("deps %q, want %q (warnings %q)", info.Deps, tt.want, info.Warnings)
			}
		})
	}
}

func TestParseSpecIncludeProvidesTags(t *testing.T) {
	spec := "%include common.inc\nName: foo\nVersion: 1\n"
	files := map[string][]byte{"common.inc": []byte("BuildRequires: fromcommon\n")}
	info, err := recipe.Parse(testConfig(t, ""), "foo.spec", []byte(spec), recipe.Options{Include: recipe.FileIncluder(files)})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(info.Deps, []string{"fromcommon"}) {
		t.Errorf("deps %q", info.Deps)
	}
}
