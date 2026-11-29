package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/manifest"
	"github.com/openSUSE/bsgo/pkg/storage"
)

func TestProjectStatusUnits(t *testing.T) {
	ctx := context.Background()
	store := storage.NewMemoryStore()
	const prj = "p"
	if err := store.CreateProject(ctx, &manifest.ProjectManifest{SchemaVersion: "v1", Project: manifest.ProjectInfo{Name: prj}}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "multi"} {
		if err := store.UpsertPackage(ctx, prj, &manifest.PackageManifest{Package: manifest.PackageInfo{Name: n}}); err != nil {
			t.Fatal(err)
		}
	}
	rows := []storage.PackageBuildState{}
	for _, arch := range []string{"x86_64", "i586"} {
		rows = append(rows,
			storage.PackageBuildState{Project: prj, Repo: "standard", Arch: arch, Package: "a", State: storage.StateSucceeded},
			storage.PackageBuildState{Project: prj, Repo: "standard", Arch: arch, Package: "multi", Flavor: "one", State: storage.StateSucceeded},
			storage.PackageBuildState{Project: prj, Repo: "standard", Arch: arch, Package: "multi", Flavor: "two", State: storage.StateFailed},
		)
	}
	rows = append(rows, storage.PackageBuildState{Project: prj, Repo: "standard", Arch: "i586", Package: "multi", Flavor: "three", State: storage.StateExcluded})
	for i := range rows {
		if err := store.UpsertBuildState(ctx, &rows[i]); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name      string
		filter    storage.BuildStateFilter
		wantUnits int
		wantPer   map[string]int // repo/arch -> units
		wantHuman []string
	}{
		{"all", storage.BuildStateFilter{}, 7, map[string]int{"standard/i586": 4, "standard/x86_64": 3},
			[]string{"Source packages:     2", "Build units:         7", "standard/i586: 2 succeeded, 1 failed, 1 excluded of 4 units"}},
		{"arch", storage.BuildStateFilter{Arch: "x86_64"}, 3, map[string]int{"standard/x86_64": 3},
			[]string{"Build units:         3", "standard/x86_64: 2 succeeded, 1 failed of 3 units"}},
		{"state", storage.BuildStateFilter{State: storage.StateExcluded}, 1, map[string]int{"standard/i586": 1},
			[]string{"standard/i586: 1 excluded of 1 units"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := loadProjectStatus(ctx, store, prj, tt.filter)
			if err != nil {
				t.Fatal(err)
			}
			if res.TotalPackages != 2 || res.TotalUnits != tt.wantUnits || sumCounts(res.Counts) != res.TotalUnits {
				t.Errorf("packages %d units %d counts %v", res.TotalPackages, res.TotalUnits, res.Counts)
			}
			got := map[string]int{}
			for _, r := range res.PerRepository {
				got[r.Repo+"/"+r.Arch] = r.TotalUnits
			}
			if len(got) != len(tt.wantPer) {
				t.Errorf("per repository %v, want %v", got, tt.wantPer)
			}
			for k, v := range tt.wantPer {
				if got[k] != v {
					t.Errorf("%s units %d, want %d", k, got[k], v)
				}
			}
			human := formatProjectStatusHuman(res, statusView{limit: defaultStatusLimit})
			for _, w := range tt.wantHuman {
				if !strings.Contains(human, w) {
					t.Errorf("human output lacks %q:\n%s", w, human)
				}
			}
			if strings.Contains(human, "No state yet") || strings.Contains(human, "Total Packages") {
				t.Errorf("stale line in output:\n%s", human)
			}
		})
	}
}
