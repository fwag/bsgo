package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/cli"
	"github.com/openSUSE/bsgo/pkg/manifest"
	"github.com/openSUSE/bsgo/pkg/scheduler/buildrepo"
	"github.com/openSUSE/bsgo/pkg/storage"
)

const patchinfoDir = "patchinfo.20251006123844251143.90520734224245"

// patchinfoRepo is a project git with a good patchinfo (the real one of
// incident 158), a bad one, a directory with other files and a plain one.
func patchinfoRepo(t *testing.T) string {
	t.Helper()
	real, err := os.ReadFile(filepath.Join("..", "patchinfo", "testdata", "open-vm-tools-158.xml"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "rel")
	files := map[string]string{
		patchinfoDir + "/_patchinfo":       string(real),
		"patchinfo.bad/_patchinfo":         "<patchinfo><bogus/></patchinfo>",
		"patchinfo.extra/_patchinfo":       string(real),
		"patchinfo.extra/README":           "x",
		"notapatch/README":                 "x",
		"patchinfo.empty/_scmsync.obsinfo": "x",
	}
	for name, content := range files {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", name)
	}
	runGit(t, dir, "commit", "-q", "-m", "init")
	runGit(t, dir, "remote", "add", "origin", "https://forge.example/products/SLFO.git")
	return dir
}

func piStore(t *testing.T) *storage.MemoryStore {
	t.Helper()
	st := storage.NewMemoryStore()
	prj := &manifest.ProjectManifest{SchemaVersion: "v1", Project: manifest.ProjectInfo{Name: "p:1"},
		Targets: map[string]manifest.BuildTarget{"standard": {Architectures: []string{"x86_64"}}}}
	if err := st.UpsertProject(context.Background(), prj); err != nil {
		t.Fatal(err)
	}
	return st
}

func runPatchinfo(t *testing.T, st storage.Store, opts []cli.RootOption, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	root := cli.NewRootCommand(st, opts...)
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(append([]string{"patchinfo"}, args...))
	err = root.Execute()
	return out.String(), errOut.String(), err
}

func treeOf(t *testing.T, repo, dir string) string {
	t.Helper()
	out, err := exec.CommandContext(context.Background(), "git", "-C", repo, "rev-parse", "rel:"+dir).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func TestPatchinfoAdd(t *testing.T) {
	repo := patchinfoRepo(t)
	st := piStore(t)
	base := []string{"add", "p:1", patchinfoDir, "--repo", repo, "--ref", "rel"}

	if _, _, err := runPatchinfo(t, st, nil, base...); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("without --yes: %v", err)
	}
	if _, err := st.GetPackage(context.Background(), "p:1", patchinfoDir); !errors.Is(err, storage.ErrNotFound) {
		t.Fatal("nothing may be stored without --yes")
	}

	out, _, err := runPatchinfo(t, st, nil, append(base, "--dry-run", "--json")...)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Package, Tree, Git, Incident, Category string
		Packages                               []string
		DryRun                                 bool `json:"dry_run"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not JSON: %v: %s", err, out)
	}
	if !doc.DryRun || doc.Incident != "158" || doc.Category != "security" || doc.Git != "https://forge.example/products/SLFO.git" ||
		doc.Tree != treeOf(t, repo, patchinfoDir) || strings.Join(doc.Packages, ",") != "open-vm-tools" {
		t.Errorf("dry run output %+v", doc)
	}
	if _, err := st.GetPackage(context.Background(), "p:1", patchinfoDir); !errors.Is(err, storage.ErrNotFound) {
		t.Fatal("a dry run must not store")
	}

	if _, _, err := runPatchinfo(t, st, nil, append(base, "--yes", "--git-url", "https://x/y.git", "--branch", "slfo-1.2")...); err != nil {
		t.Fatal(err)
	}
	pkg, err := st.GetPackage(context.Background(), "p:1", patchinfoDir)
	if err != nil {
		t.Fatal(err)
	}
	if pkg.Patchinfo == nil || pkg.Patchinfo.Tree != treeOf(t, repo, patchinfoDir) || pkg.Patchinfo.Path != patchinfoDir ||
		!strings.Contains(pkg.Patchinfo.XML, `incident="158"`) || pkg.Source.Git != "https://x/y.git" || pkg.Source.Branch != "slfo-1.2" ||
		pkg.Source.Commit != "" || !pkg.Build.Enabled {
		t.Errorf("stored %+v %+v", pkg, pkg.Patchinfo)
	}
}

func TestPatchinfoAddErrors(t *testing.T) {
	repo := patchinfoRepo(t)
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"unknown project", []string{"add", "nope", patchinfoDir, "--repo", repo, "--ref", "rel", "--yes"}, "project \"nope\" not found"},
		{"bad patchinfo", []string{"add", "p:1", "patchinfo.bad", "--repo", repo, "--ref", "rel", "--yes"}, "bad patchinfo patchinfo.bad"},
		{"other files", []string{"add", "p:1", "patchinfo.extra", "--repo", repo, "--ref", "rel", "--yes"}, `unexpected file "README"`},
		{"no _patchinfo", []string{"add", "p:1", "patchinfo.empty", "--repo", repo, "--ref", "rel", "--yes"}, "has no _patchinfo"},
		{"not a patchinfo", []string{"add", "p:1", "notapatch", "--repo", repo, "--ref", "rel", "--yes"}, "unexpected file"},
		{"missing directory", []string{"add", "p:1", "nothing", "--repo", repo, "--ref", "rel", "--yes"}, "has no directory"},
		{"traversal", []string{"add", "p:1", "../x", "--repo", repo, "--ref", "rel", "--yes"}, "invalid patchinfo directory"},
		{"option as directory", []string{"add", "--repo", repo, "--ref", "rel", "--yes", "--", "p:1", "-x"}, "invalid patchinfo directory"},
		{"missing flags", []string{"add", "p:1", patchinfoDir, "--yes"}, "required flag"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := piStore(t)
			_, _, err := runPatchinfo(t, st, nil, tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want %q", err, tc.want)
			}
		})
	}
}

func TestPatchinfoAddNeedsAGitURL(t *testing.T) {
	repo := patchinfoRepo(t)
	runGit(t, repo, "remote", "remove", "origin")
	_, _, err := runPatchinfo(t, piStore(t), nil, "add", "p:1", patchinfoDir, "--repo", repo, "--ref", "rel", "--yes")
	if err == nil || !strings.Contains(err.Error(), "--git-url") {
		t.Errorf("error %v", err)
	}
}

type fakeObjects map[string][]byte

func (f fakeObjects) GetObject(_ context.Context, key string) ([]byte, error) {
	if d, ok := f[key]; ok {
		return d, nil
	}
	return nil, errors.New("not found: " + key)
}

func openFake(f fakeObjects) []cli.RootOption {
	return []cli.RootOption{cli.WithObjectReaderOpener(func(context.Context) (cli.ObjectReader, func(), error) { return f, nil, nil })}
}

func piWorld(t *testing.T) (*storage.MemoryStore, string) {
	t.Helper()
	repo := patchinfoRepo(t)
	st := piStore(t)
	if _, _, err := runPatchinfo(t, st, nil, "add", "p:1", patchinfoDir, "--repo", repo, "--ref", "rel", "--yes"); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*storage.PackageBuildState{
		{Project: "p:1", Repo: "standard", Arch: "x86_64", Package: patchinfoDir, State: storage.StateSucceeded, SourceCommit: "t", Meta: "m"},
		{Project: "p:1", Repo: "standard", Arch: "i586", Package: patchinfoDir, State: storage.StateExcluded, Details: "package whitelist"},
	} {
		if err := st.UpsertBuildState(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	return st, patchinfoDir
}

func TestPatchinfoList(t *testing.T) {
	st, name := piWorld(t)
	out, _, err := runPatchinfo(t, st, nil, "list", "p:1", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var list []struct {
		Name, Incident, Category, Rating, Summary string
		Packages                                  []string
		States                                    []struct{ Repo, Arch, State, Details string }
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if len(list) != 1 || list[0].Name != name || list[0].Incident != "158" || list[0].Rating != "important" ||
		list[0].Summary != "Security update of open-vm-tools" || len(list[0].States) != 2 {
		t.Errorf("list %+v", list)
	}

	out, _, err = runPatchinfo(t, st, nil, "list", "p:1", "--arch", "x86_64", "--state", "succeeded", "--json")
	if err != nil || !strings.Contains(out, `"succeeded"`) || strings.Contains(out, "i586") {
		t.Errorf("filtered list %s %v", out, err)
	}
	out, _, err = runPatchinfo(t, st, nil, "list", "p:1", "--state", "blocked", "--json")
	if err != nil || strings.TrimSpace(out) != "[]" {
		t.Errorf("no match must be an empty array, got %q %v", out, err)
	}
	empty, _, err := runPatchinfo(t, piStore(t), nil, "list", "p:1", "--json")
	if err != nil || strings.TrimSpace(empty) != "[]" {
		t.Errorf("no patchinfos must be an empty array, got %q %v", empty, err)
	}
	human, _, err := runPatchinfo(t, st, nil, "list", "p:1")
	if err != nil || !strings.Contains(human, "incident=158") || strings.Contains(human, "\x1b[") {
		t.Errorf("human list %q %v", human, err)
	}
}

func TestPatchinfoShow(t *testing.T) {
	st, name := piWorld(t)
	prefix := buildrepo.ArtifactPrefix(buildrepo.Prpa{Project: "p:1", Repo: "standard", Arch: "x86_64"}, name)
	objs := fakeObjects{prefix + "updateinfo.xml": []byte("<updates/>\n")}

	out, _, err := runPatchinfo(t, st, openFake(objs), "show", "p:1", name, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Incident      string
		Description   string
		UpdateinfoXML string `json:"updateinfo_xml"`
		Issues        []struct{ Tracker, ID string }
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if doc.Incident != "158" || doc.UpdateinfoXML != "<updates/>\n" || len(doc.Issues) != 3 || !strings.Contains(doc.Description, "open-vm-tools 13.0.5") {
		t.Errorf("show %+v", doc)
	}

	human, _, err := runPatchinfo(t, st, openFake(objs), "show", "p:1", name)
	if err != nil || !strings.Contains(human, "state standard/x86_64: succeeded") || !strings.Contains(human, "<updates/>") {
		t.Errorf("human show %q %v", human, err)
	}
	if _, _, err := runPatchinfo(t, st, openFake(fakeObjects{}), "show", "p:1", name); err == nil || !strings.Contains(err.Error(), "updateinfo.xml") {
		t.Errorf("a missing updateinfo.xml must fail: %v", err)
	}
	if _, _, err := runPatchinfo(t, st, nil, "show", "p:1", "nothing"); err == nil {
		t.Error("an unknown package must fail")
	}
}

func TestPatchinfoShowErrors(t *testing.T) {
	st, name := piWorld(t)
	if err := st.UpsertPackage(context.Background(), "p:1", &manifest.PackageManifest{
		SchemaVersion: "v1", Package: manifest.PackageInfo{Name: "bash"}, Source: manifest.PackageSource{Git: "g"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPatchinfo(t, st, nil, "show", "p:1", "bash"); err == nil || !strings.Contains(err.Error(), "not a patchinfo") {
		t.Errorf("error %v", err)
	}
	// a second succeeded architecture makes the choice ambiguous
	err := st.UpsertBuildState(context.Background(), &storage.PackageBuildState{
		Project: "p:1", Repo: "standard", Arch: "aarch64", Package: name, State: storage.StateSucceeded, SourceCommit: "t", Meta: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPatchinfo(t, st, openFake(fakeObjects{}), "show", "p:1", name); err == nil || !strings.Contains(err.Error(), "--arch") {
		t.Errorf("error %v", err)
	}
	// before the first build the manifest alone is shown
	st2 := piStore(t)
	repo := patchinfoRepo(t)
	if _, _, err := runPatchinfo(t, st2, nil, "add", "p:1", name, "--repo", repo, "--ref", "rel", "--yes"); err != nil {
		t.Fatal(err)
	}
	out, _, err := runPatchinfo(t, st2, nil, "show", "p:1", name, "--json")
	if err != nil || !strings.Contains(out, `"updateinfo_xml": ""`) || !strings.Contains(out, `"states": []`) {
		t.Errorf("%s %v", out, err)
	}
}
