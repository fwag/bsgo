package cli_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/manifest"
	"github.com/openSUSE/bsgo/pkg/storage"
	"gopkg.in/yaml.v3"
)

func depStore(t *testing.T) storage.Store {
	t.Helper()
	store := storage.NewMemoryStore()
	prj := &manifest.ProjectManifest{
		SchemaVersion: "v1",
		Project:       manifest.ProjectInfo{Name: "p"},
		Targets: map[string]manifest.BuildTarget{"standard": {
			Architectures: []string{"x86_64", "i586"},
			Dependencies: []manifest.DependencySource{
				{Project: "base", Target: "standard"},
				{URL: "http://b/", Type: "rpm-md", Name: "OLD:1.1/standard"},
			},
		}},
	}
	if err := store.UpsertProject(context.Background(), prj); err != nil {
		t.Fatal(err)
	}
	return store
}

func storedYAML(t *testing.T, store storage.Store) string {
	t.Helper()
	prj, err := store.GetProject(context.Background(), "p")
	if err != nil {
		t.Fatal(err)
	}
	data, err := yaml.Marshal(prj)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDependencySet(t *testing.T) {
	base := []string{"dependency", "set", "p", "--target", "standard", "--name", "OLD:1.1/standard"}
	tests := []struct {
		name        string
		extra       []string
		wantErr     string
		wantArchs   []string
		wantPrev    []string
		wantChanged bool
		wantStored  bool
	}{
		{"restrict", []string{"--archs", "i586", "--yes"}, "", []string{"i586"}, []string{}, true, true},
		{"sorted deduplicated", []string{"--archs", "x86_64,i586,i586", "--yes"}, "", []string{"i586", "x86_64"}, []string{}, true, true},
		{"dry run stores nothing", []string{"--archs", "i586", "--dry-run"}, "", []string{"i586"}, []string{}, true, false},
		{"all archs on unrestricted is a no-op", []string{"--all-archs", "--yes"}, "", []string{}, []string{}, false, false},
		{"needs yes", []string{"--archs", "i586"}, "--yes", nil, nil, false, false},
		{"needs archs or all", []string{"--yes"}, "required", nil, nil, false, false},
		{"exclusive", []string{"--archs", "i586", "--all-archs", "--yes"}, "mutually exclusive", nil, nil, false, false},
		{"empty archs", []string{"--archs", "", "--yes"}, "", nil, nil, false, false},
		{"foreign arch", []string{"--archs", "s390x", "--yes"}, "not an architecture", nil, nil, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := depStore(t)
			before := storedYAML(t, store)
			stdout, _, err := runCLI(t, store, append(append([]string{}, base...), append(tc.extra, "--json")...)...)
			if tc.wantErr != "" || tc.wantArchs == nil {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
				}
				if storedYAML(t, store) != before {
					t.Fatal("project modified despite error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var doc dependencySetDoc
			if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
				t.Fatalf("%v\n%s", err, stdout)
			}
			if !reflect.DeepEqual(doc.Archs, tc.wantArchs) || !reflect.DeepEqual(doc.PreviousArchs, tc.wantPrev) || doc.Changed != tc.wantChanged {
				t.Errorf("doc = %+v", doc)
			}
			if strings.Contains(stdout, "null") {
				t.Errorf("null in JSON: %s", stdout)
			}
			if stored := storedYAML(t, store) != before; stored != tc.wantStored {
				t.Errorf("stored change = %v, want %v", stored, tc.wantStored)
			}
		})
	}
}

type dependencySetDoc struct {
	Archs         []string `json:"archs"`
	PreviousArchs []string `json:"previous_archs"`
	Changed       bool     `json:"changed"`
}

func TestDependencySetRoundTripAndErrors(t *testing.T) {
	store := depStore(t)
	name := []string{"dependency", "set", "p", "--target", "standard", "--name", "OLD:1.1/standard"}
	before := storedYAML(t, store)
	if _, _, err := runCLI(t, store, append(name, "--archs", "i586", "--yes")...); err != nil {
		t.Fatal(err)
	}
	if got := storedYAML(t, store); !strings.Contains(got, "archs:\n") || got == before {
		t.Fatalf("archs not stored:\n%s", got)
	}
	stdout, _, err := runCLI(t, store, append(name, "--all-archs", "--yes", "--json")...)
	if err != nil {
		t.Fatal(err)
	}
	var doc dependencySetDoc
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil || !reflect.DeepEqual(doc.PreviousArchs, []string{"i586"}) || !doc.Changed {
		t.Fatalf("doc = %+v, %v", doc, err)
	}
	if storedYAML(t, store) != before {
		t.Error("--all-archs did not restore byte-identical YAML")
	}
	for _, args := range [][]string{
		{"dependency", "set", "p", "--target", "nope", "--name", "x", "--archs", "i586", "--yes"},
		{"dependency", "set", "p", "--target", "standard", "--name", "zzz", "--archs", "i586", "--yes"},
		{"dependency", "set", "none", "--target", "standard", "--name", "x", "--archs", "i586", "--yes"},
	} {
		if _, _, err := runCLI(t, store, args...); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}
	// A project entry is addressed by project/target.
	if _, _, err := runCLI(t, store, "dependency", "set", "p", "--target", "standard", "--name", "base/standard", "--archs", "x86_64", "--yes"); err != nil {
		t.Fatal(err)
	}
}

func TestDependencyList(t *testing.T) {
	store := depStore(t)
	if _, _, err := runCLI(t, store, "dependency", "set", "p", "--target", "standard", "--name", "OLD:1.1/standard", "--archs", "i586", "--yes"); err != nil {
		t.Fatal(err)
	}
	stdout, _, err := runCLI(t, store, "dependency", "list", "p", "--target", "standard", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Architectures []string `json:"architectures"`
		Dependencies  []struct {
			Key, Kind string
			Archs     []string
		} `json:"dependencies"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Dependencies) != 2 || doc.Dependencies[0].Key != "base/standard" || doc.Dependencies[0].Kind != "project" ||
		len(doc.Dependencies[0].Archs) != 0 || doc.Dependencies[1].Key != "OLD:1.1/standard" ||
		!reflect.DeepEqual(doc.Dependencies[1].Archs, []string{"i586"}) || strings.Contains(stdout, "null") {
		t.Errorf("doc = %+v\n%s", doc, stdout)
	}
	if _, _, err := runCLI(t, store, "dependency", "list", "p", "--target", "nope"); err == nil {
		t.Error("unknown target must fail")
	}
}
