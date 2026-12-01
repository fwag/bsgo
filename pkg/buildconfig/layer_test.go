package buildconfig_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/buildconfig"
	"github.com/openSUSE/bsgo/pkg/manifest"
)

func prj(name string, cfg *manifest.ProjectConfig) *manifest.ProjectManifest {
	return &manifest.ProjectManifest{Project: manifest.ProjectInfo{Name: name}, PublicConfig: cfg}
}

func loader(ps ...*manifest.ProjectManifest) buildconfig.Loader {
	return func(name string) (*manifest.ProjectManifest, error) {
		for _, p := range ps {
			if p.Project.Name == name {
				return p, nil
			}
		}
		return nil, nil
	}
}

func TestLayerOrderAndHeaders(t *testing.T) {
	base := prj("base", &manifest.ProjectConfig{Prefer: []string{"from-base"}})
	top := prj("base:top", &manifest.ProjectConfig{Prefer: []string{"from-top"}})
	path := []buildconfig.PathElem{{Project: "base:top", Repo: "standard"}, {Project: "base", Repo: "standard"}}
	sched, worker, err := buildconfig.Layer("base:top", "standard", path, loader(base, top))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := strings.CutSuffix(worker, "\nMacros:\n%_project base:top\n%_repository standard\n%distribution base:top\n:Macros\n"); !ok || got != sched {
		t.Errorf("without Macros: worker must be the scheduler text plus the concatconfigs macros:\n%s", worker)
	}
	iBase, iTop := strings.Index(sched, "### from base\n"), strings.Index(sched, "### from base:top\n")
	if iBase < 0 || iTop < 0 || iBase > iTop {
		t.Fatalf("furthest dependency must come first:\n%s", sched)
	}
	c, err := buildconfig.Parse(sched, "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.Prefer, " ") != "from-base from-top" {
		t.Errorf("prefer = %v, want base entries first without duplicates", c.Prefer)
	}
}

func TestLayerKeepsReadConfigListSemantics(t *testing.T) {
	// Layering is textual: list directives append as in Build::read_config,
	// so an entry repeated by two path elements appears twice. Consumers
	// treat Prefer as a set.
	both := &manifest.ProjectConfig{Prefer: []string{"same"}}
	path := []buildconfig.PathElem{{Project: "b", Repo: "r"}, {Project: "a", Repo: "r"}}
	sched, _, err := buildconfig.Layer("b", "r", path, loader(prj("a", both), prj("b", both)))
	if err != nil {
		t.Fatal(err)
	}
	c, err := buildconfig.Parse(sched, "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.Prefer, " ") != "same same" {
		t.Errorf("prefer = %v, want read_config append semantics", c.Prefer)
	}
}

func TestLayerSkipsUnknownAndConfiglessElements(t *testing.T) {
	known := prj("known", &manifest.ProjectConfig{Prefer: []string{"k"}})
	noConfig := &manifest.ProjectManifest{Project: manifest.ProjectInfo{Name: "plain"}}
	path := []buildconfig.PathElem{
		{Project: "known", Repo: "r"},
		{Project: "dod", Repo: "r", URL: "https://example.invalid/"},
		{Project: "plain", Repo: "r"},
	}
	sched, _, err := buildconfig.Layer("known", "r", path, loader(known, noConfig))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(sched, "### from") != 1 || !strings.Contains(sched, "### from known\n") {
		t.Errorf("only the project with a config must contribute:\n%s", sched)
	}
}

func TestLayerFromScratchDiscardsEarlierElements(t *testing.T) {
	dep := prj("dep", &manifest.ProjectConfig{Prefer: []string{"dropped"}})
	own := prj("own", &manifest.ProjectConfig{FromScratch: true, Prefer: []string{"kept"}})
	path := []buildconfig.PathElem{{Project: "own", Repo: "r"}, {Project: "dep", Repo: "r"}}
	sched, _, err := buildconfig.Layer("own", "r", path, loader(dep, own))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sched, "dropped") || strings.Contains(sched, "### from dep") {
		t.Errorf("FromScratch must discard the dependency:\n%s", sched)
	}
	c, err := buildconfig.Parse(sched, "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.Prefer, " ") != "kept" {
		t.Errorf("prefer = %v", c.Prefer)
	}
}

func TestLayerSchedulerStripsMacros(t *testing.T) {
	p := prj("p", &manifest.ProjectConfig{Prefer: []string{"x"}, Macros: "%vendor SUSE\n%other 1\n"})
	sched, worker, err := buildconfig.Layer("p", "r", nil, loader(p))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sched, "vendor") || strings.Contains(strings.ToLower(sched), "macros:") {
		t.Errorf("scheduler text keeps Macros:\n%s", sched)
	}
	if !strings.Contains(worker, "Macros:\n%vendor SUSE\n%other 1\n:Macros\n") {
		t.Errorf("worker text lost Macros:\n%s", worker)
	}
	const addedLines = 6 // the concatconfigs Macros: block appended to the worker text
	if strings.Count(sched, "\n") != strings.Count(worker, "\n")-addedLines {
		t.Errorf("stripping must keep the line count (scheduler %d, worker %d)",
			strings.Count(sched, "\n"), strings.Count(worker, "\n"))
	}
}

func TestLayerLoaderError(t *testing.T) {
	boom := errors.New("boom")
	_, _, err := buildconfig.Layer("p", "r", nil, func(string) (*manifest.ProjectManifest, error) { return nil, boom })
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func TestStripMacros(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"none", "a\nb\n", "a\nb\n"},
		{"block keeps line count", "a\nMacros:\nx\ny\n:Macros\nb\n", "a\n\n\n\n\nb\n"},
		{"case and blanks", "  mAcRoS:  \n%x 1\n  :MACROS \nz\n", "\n\n\nz\n"},
		{"unterminated block runs to the end", "a\nMacros:\nx\ny\n", "a\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildconfig.StripMacros(tc.in); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPathFromTarget(t *testing.T) {
	p := &manifest.ProjectManifest{
		Project: manifest.ProjectInfo{Name: "SUSE:SLFO:1.2"},
		Targets: map[string]manifest.BuildTarget{
			"standard": {Dependencies: []manifest.DependencySource{
				{Project: "SUSE:SLFO:Base", Target: "standard"},
				{URL: "https://example.invalid/", Name: "SUSE:SLFO:1.1/standard"},
			}},
			"bad-url":  {Dependencies: []manifest.DependencySource{{URL: "https://example.invalid/"}}},
			"bad-dep":  {Dependencies: []manifest.DependencySource{{Project: "x"}}},
			"no-deps":  {},
			"url-name": {Dependencies: []manifest.DependencySource{{URL: "u", Name: "noslash"}}},
		},
	}
	got, err := buildconfig.PathFromTarget(p, "standard")
	if err != nil {
		t.Fatal(err)
	}
	want := []buildconfig.PathElem{
		{Project: "SUSE:SLFO:1.2", Repo: "standard"},
		{Project: "SUSE:SLFO:Base", Repo: "standard"},
		{Project: "SUSE:SLFO:1.1", Repo: "standard", URL: "https://example.invalid/"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if only, err := buildconfig.PathFromTarget(p, "no-deps"); err != nil || len(only) != 1 {
		t.Errorf("no-deps: %v %v", only, err)
	}
	for _, bad := range []string{"bad-url", "bad-dep", "url-name"} {
		if _, err := buildconfig.PathFromTarget(p, bad); err == nil {
			t.Errorf("%s: expected an error", bad)
		}
	}
}

func TestPathFromTargetCarriesArchs(t *testing.T) {
	p := &manifest.ProjectManifest{
		Project: manifest.ProjectInfo{Name: "own"},
		Targets: map[string]manifest.BuildTarget{
			"standard": {Architectures: []string{"x86_64", "i586"}, Dependencies: []manifest.DependencySource{
				{Project: "base", Target: "standard", Archs: []string{"x86_64"}},
				{URL: "u", Name: "boot/standard", Archs: []string{"i586"}},
			}},
		},
	}
	got, err := buildconfig.PathFromTarget(p, "standard")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		idx  int
		arch string
		want bool
	}{
		{0, "x86_64", true}, {0, "i586", true},
		{1, "x86_64", true}, {1, "i586", false},
		{2, "x86_64", false}, {2, "i586", true}, {2, "s390x", false},
	}
	for _, tt := range tests {
		if g := got[tt.idx].AppliesTo(tt.arch); g != tt.want {
			t.Errorf("elem %d AppliesTo(%s) = %v, want %v", tt.idx, tt.arch, g, tt.want)
		}
	}
}

func TestLayerIgnoresArchs(t *testing.T) {
	load := loader(prj("a", &manifest.ProjectConfig{Prefer: []string{"pa"}}), prj("b", &manifest.ProjectConfig{Prefer: []string{"pb"}}))
	plain := []buildconfig.PathElem{{Project: "b", Repo: "r"}, {Project: "a", Repo: "r"}}
	filtered := []buildconfig.PathElem{{Project: "b", Repo: "r"}, {Project: "a", Repo: "r", Archs: []string{"i586"}}}
	s1, w1, err := buildconfig.Layer("b", "r", plain, load)
	if err != nil {
		t.Fatal(err)
	}
	s2, w2, err := buildconfig.Layer("b", "r", filtered, load)
	if err != nil {
		t.Fatal(err)
	}
	if s1 != s2 || w1 != w2 || !strings.Contains(s1, "pa") {
		t.Errorf("archs changed config layering:\n%s\n---\n%s", s1, s2)
	}
}

func TestItems(t *testing.T) {
	text := "# c\n%define a 1\n%define b x \\\n  y\nMacros:\n%m 1\n:Macros\n%if 0\nPrefer: z\n%endif\n"
	items := buildconfig.Items(text)
	if len(items) != 7 {
		t.Fatalf("got %d items: %+v", len(items), items)
	}
	if items[2].Raw != "%define b x \\\n  y" || items[2].Line != 3 {
		t.Errorf("continuation not joined: %+v", items[2])
	}
	if !items[3].Macros || items[3].Body != "%m 1\n" || items[3].Line != 5 {
		t.Errorf("macros item: %+v", items[3])
	}
	if items[4].Line != 8 {
		t.Errorf("line after macros block = %d, want 8", items[4].Line)
	}
}
