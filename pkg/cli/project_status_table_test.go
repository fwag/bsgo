package cli

import (
	"strings"
	"testing"
)

func TestProjectStatusTableGolden(t *testing.T) {
	two := []RepoCountsEntry{
		{Repo: "standard", Arch: "i586", TotalUnits: 4, Counts: map[string]int{"succeeded": 2, "failed": 1, "excluded": 1}},
		{Repo: "standard", Arch: "x86_64", TotalUnits: 6, Counts: map[string]int{"succeeded": 3, "failed": 1, "blocked": 1, "building": 1}},
	}
	tests := []struct {
		name   string
		rows   []RepoCountsEntry
		units  int
		golden string
		absent []string
	}{
		{"two archs and flavors", two, 10, "project_status_table.golden", []string{"scheduled", "disabled", "unresolvable"}},
		{"excluded-only arch", []RepoCountsEntry{
			{Repo: "standard", Arch: "ppc64le", TotalUnits: 2, Counts: map[string]int{"excluded": 2}},
			{Repo: "standard", Arch: "x86_64", TotalUnits: 1, Counts: map[string]int{"succeeded": 1}},
		}, 3, "project_status_table_excluded.golden", []string{"failed"}},
		{"filtered by arch", two[1:], 6, "project_status_table_arch.golden", []string{"excluded", "i586"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := &ProjectStatusResult{Project: "p", TotalPackages: 3, TotalUnits: tt.units, PerRepository: tt.rows}
			got := formatProjectStatusHuman(res, statusView{limit: defaultStatusLimit})
			for _, a := range tt.absent {
				if strings.Contains(got, a) {
					t.Errorf("zero column %q shown:\n%s", a, got)
				}
			}
			checkGolden(t, tt.golden, got)
		})
	}
}

func TestProjectStatusTableNoANSIWhenNotTTY(t *testing.T) {
	rows := []RepoCountsEntry{
		{Repo: "standard", Arch: "x86_64", TotalUnits: 4, Counts: map[string]int{"succeeded": 3, "failed": 1}},
	}
	res := &ProjectStatusResult{Project: "p", TotalPackages: 4, TotalUnits: 4, PerRepository: rows}
	got := formatProjectStatusHuman(res, statusView{limit: defaultStatusLimit})
	if strings.Contains(got, "\x1b") {
		t.Errorf("ANSI escape in non-TTY output:\n%q", got)
	}
}
