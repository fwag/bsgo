package cli

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/lipgloss/table"
	"github.com/openSUSE/bsgo/pkg/storage"
	"github.com/spf13/cobra"
)

// defaultStatusLimit is the default number of packages listed per state in
// human output.
const defaultStatusLimit = 15

// statusView selects how much of the status the human output shows.
type statusView struct {
	// limit bounds the packages listed per state; zero lists all of them.
	limit int
	// verbose lists the full reason of every blocked package.
	verbose bool
}

// PackageStateEntry is the persisted build state of one package/flavor in one repo and arch.
type PackageStateEntry struct {
	Package   string `json:"package"`
	Flavor    string `json:"flavor,omitempty"`
	Repo      string `json:"repo"`
	Arch      string `json:"arch"`
	State     string `json:"state"`
	Details   string `json:"details,omitempty"`
	JobID     string `json:"job_id,omitempty"`
	UpdatedAt string `json:"updated_at"`
	// BuildingSeconds is how long a building package has been building
	// (since it was dispatched to a worker); 0 for other states.
	BuildingSeconds int64 `json:"building_seconds,omitempty"`
	// Worker is the worker running a building package, when known (watch only).
	Worker string `json:"worker,omitempty"`
	// Blocked is the structured reason of a blocked package: the source
	// packages it waits for and the unfinished cycles.
	Blocked *storage.BlockedReason `json:"blocked,omitempty"`
}

// ProjectStatusResult is the machine contract of `bsgo project status --json`.
// Counts always equals `SELECT state, count(*) FROM package_build_state` for the same filters.
//
// TotalPackages counts source packages of the project, not build units. The
// state counts (Counts, Succeeded, ...) count build units: one row per
// package, multibuild flavor, repository and architecture, so their sum is
// TotalUnits and can exceed TotalPackages. PerRepository breaks the units
// down by repository and architecture.
type ProjectStatusResult struct {
	Project       string `json:"project"`
	Repo          string `json:"repo,omitempty"`
	Arch          string `json:"arch,omitempty"`
	StateFilter   string `json:"state_filter,omitempty"`
	TotalPackages int    `json:"total_packages"`
	// TotalUnits is the number of build units matching the filters; Counts adds up to it.
	TotalUnits   int            `json:"total_units"`
	Counts       map[string]int `json:"counts"`
	Succeeded    int            `json:"succeeded"`
	Building     int            `json:"building"`
	Failed       int            `json:"failed"`
	Unresolvable int            `json:"unresolvable"`
	Pending      int            `json:"pending"`
	Dispatching  int            `json:"dispatching"`
	// Repositories is the repository state of every (repo, arch) the backend
	// recorded one for, in OBS terms (building, blocked, finished, publishing,
	// published, unpublished, broken).
	Repositories []RepoStateEntry `json:"repositories"`
	// PerRepository is the unit count and state counts of every repository and
	// architecture that has units matching the filters.
	PerRepository []RepoCountsEntry   `json:"per_repository"`
	Packages      []PackageStateEntry `json:"packages"`
}

// RepoCountsEntry holds the build unit counts of one repository and architecture.
type RepoCountsEntry struct {
	Repo       string         `json:"repo"`
	Arch       string         `json:"arch"`
	TotalUnits int            `json:"total_units"`
	Counts     map[string]int `json:"counts"`
}

// RepoStateEntry is the state of one repository and architecture.
type RepoStateEntry struct {
	Repo    string `json:"repo"`
	Arch    string `json:"arch"`
	State   string `json:"state"`
	Details string `json:"details,omitempty"`
}

func newProjectStatusCmd(store storage.Store, opts *OutputOptions) *cobra.Command {
	var filter storage.BuildStateFilter
	view := statusView{limit: defaultStatusLimit}
	var all bool

	cmd := &cobra.Command{
		Use:   "status <project>",
		Short: "Display persisted build state for the packages of a project",
		Long: `Display the build state of every package of a project as persisted in the
control-plane database (table package_build_state).

Valid values for --state: ` + strings.Join(storage.ValidBuildStates, ", ") + `.
With --json the command prints one deterministic JSON document on stdout:
per-state counts, the repository state of every repository and architecture
(repositories: repo, arch, state, details) and one entry per package with its
state and details. Repository states: ` + strings.Join(storage.ValidRepoStates, ", ") + `.

Blocked packages: the details name the source packages (with their state) a
package waits for, for example "blocked: libxml2 (building), perl (scheduled)
+3 more". A package that waits for a source package that is itself built but
is held back because its dependency cycle is not finished reads "blocked:
dependency cycle not finished (gcc15 building)". With --json each blocked
package carries the complete structured reason in "blocked" (producers with
their binaries and state, cycles with held and in-flight members).

The human output lists at most --limit packages per state and says how many
are hidden; --all lists every package, --verbose adds the full reason of each
blocked package. --json is always complete and ignores --limit and --all.
For one package use "bsgo package why".`,
		Example: `  bsgo project status SUSE:SLFO:1.2
  bsgo project status SUSE:SLFO:1.2 --state blocked --all --verbose
  bsgo project status SUSE:SLFO:1.2 --limit 50
  bsgo project status SUSE:SLFO:1.2 --repo standard --arch x86_64 --state unresolvable --json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if filter.State != "" && !storage.IsValidBuildState(filter.State) {
				return fmt.Errorf("invalid --state %q (valid: %s)", filter.State, strings.Join(storage.ValidBuildStates, ", "))
			}
			if view.limit < 0 {
				return fmt.Errorf("invalid --limit %d (must be 0 or more; 0 lists all)", view.limit)
			}
			if all {
				view.limit = 0
			}
			res, err := loadProjectStatus(cmd.Context(), store, args[0], filter)
			if err != nil {
				return err
			}
			humanView := formatProjectStatusHuman(res, view)
			return Render(cmd.OutOrStdout(), humanView, res, fmt.Sprintf("%d/%d", res.Succeeded, res.TotalPackages), *opts)
		},
	}

	cmd.Flags().StringVar(&filter.Repo, "repo", "", "Only show states for this repository (build target)")
	cmd.Flags().StringVar(&filter.Arch, "arch", "", "Only show states for this architecture")
	cmd.Flags().StringVar(&filter.State, "state", "", "Only show packages in this state")
	cmd.Flags().BoolVar(&all, "all", false, "List every package of each state in the human output (--json is always complete)")
	cmd.Flags().IntVar(&view.limit, "limit", defaultStatusLimit, "Packages listed per state in the human output; 0 lists all")
	cmd.Flags().BoolVar(&view.verbose, "verbose", false, "Show the full reason of each blocked package")
	return cmd
}

func loadProjectStatus(ctx context.Context, store storage.Store, projectName string, filter storage.BuildStateFilter) (*ProjectStatusResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := store.GetProject(ctx, projectName); err != nil {
		return nil, fmt.Errorf("project '%s' not found: %w", projectName, err)
	}
	pkgs, err := store.ListPackages(ctx, projectName)
	if err != nil {
		return nil, fmt.Errorf("failed listing packages: %w", err)
	}
	counts, err := store.CountBuildStates(ctx, projectName, filter)
	if err != nil {
		return nil, fmt.Errorf("failed counting build states: %w", err)
	}
	states, err := store.ListBuildStates(ctx, projectName, filter)
	if err != nil {
		return nil, fmt.Errorf("failed listing build states: %w", err)
	}

	repos, err := loadRepoStates(ctx, store, projectName, filter)
	if err != nil {
		return nil, err
	}

	res := &ProjectStatusResult{
		Project:       projectName,
		Repo:          filter.Repo,
		Arch:          filter.Arch,
		StateFilter:   filter.State,
		TotalPackages: len(pkgs),
		TotalUnits:    sumCounts(counts),
		Counts:        counts,
		Succeeded:     counts[storage.StateSucceeded],
		Building:      counts[storage.StateBuilding],
		Failed:        counts[storage.StateFailed],
		Unresolvable:  counts[storage.StateUnresolvable],
		Pending:       counts[storage.StateScheduled],
		Dispatching:   counts[storage.StateDispatching],
		Repositories:  repos,
		PerRepository: perRepository(states),
		Packages:      make([]PackageStateEntry, 0, len(states)),
	}
	now := time.Now()
	for _, st := range states {
		res.Packages = append(res.Packages, stateEntry(st, now))
	}
	return res, nil
}

// loadRepoStates lists the recorded repository states matching the repo and
// arch of filter.
func loadRepoStates(ctx context.Context, store storage.Store, project string, filter storage.BuildStateFilter) ([]RepoStateEntry, error) {
	rows, err := store.ListPrpaStates(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("failed listing repository states: %w", err)
	}
	out := []RepoStateEntry{}
	for _, r := range rows {
		if (filter.Repo != "" && filter.Repo != r.Repo) || (filter.Arch != "" && filter.Arch != r.Arch) {
			continue
		}
		out = append(out, RepoStateEntry{Repo: r.Repo, Arch: r.Arch, State: r.State, Details: r.Details})
	}
	return out, nil
}

// stateEntry converts a persisted build state row into its JSON entry.
func stateEntry(st *storage.PackageBuildState, now time.Time) PackageStateEntry {
	return PackageStateEntry{
		Package:         st.Package,
		Flavor:          st.Flavor,
		Repo:            st.Repo,
		Arch:            st.Arch,
		State:           st.State,
		Details:         st.Details,
		JobID:           st.JobID,
		UpdatedAt:       st.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z"),
		BuildingSeconds: buildingSeconds(st, now),
		Blocked:         st.Blocked,
	}
}

// perRepository groups build unit rows by repository and architecture.
func perRepository(states []*storage.PackageBuildState) []RepoCountsEntry {
	pos := map[[2]string]int{}
	out := []RepoCountsEntry{}
	for _, st := range states {
		k := [2]string{st.Repo, st.Arch}
		i, ok := pos[k]
		if !ok {
			i = len(out)
			pos[k] = i
			out = append(out, RepoCountsEntry{Repo: st.Repo, Arch: st.Arch, Counts: map[string]int{}})
		}
		out[i].TotalUnits++
		out[i].Counts[st.State]++
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].Arch < out[j].Arch
	})
	return out
}

// sumCounts adds up the per-state counts, that is the number of build units.
func sumCounts(counts map[string]int) int {
	n := 0
	for _, c := range counts {
		n += c
	}
	return n
}

// buildingSeconds is the time a building package has spent building.
func buildingSeconds(st *storage.PackageBuildState, now time.Time) int64 {
	if st.State != storage.StateBuilding || st.UpdatedAt.IsZero() {
		return 0
	}
	return int64(max(now.Sub(st.UpdatedAt), 0) / time.Second)
}

func formatProjectStatusHuman(res *ProjectStatusResult, view statusView) string {
	var sb strings.Builder
	sb.WriteString(titleStyle.Render(fmt.Sprintf("📦 Project Status: %s", res.Project)) + "\n\n")

	fmt.Fprintf(&sb, "%-17s %s\n", "Source packages:", lipgloss.NewStyle().Bold(true).Render(fmt.Sprintf("%d", res.TotalPackages)))
	fmt.Fprintf(&sb, "%-17s %s\n", "Build units:", lipgloss.NewStyle().Bold(true).Render(fmt.Sprintf("%d", res.TotalUnits)))

	writePerRepository(&sb, res.PerRepository)
	writeRepositories(&sb, res.Repositories)
	writeStateSample(&sb, res, view, "building", "Currently building", "#00BFFF")
	writeStateSample(&sb, res, view, "failed", "Failed packages", "#FF3333")
	writeStateSample(&sb, res, view, "unresolvable", "Unresolvable packages", "#E5C07B")
	writeStateSample(&sb, res, view, "blocked", "Blocked packages", "#C678DD")
	writeStateSample(&sb, res, view, "broken", "Broken packages", "#FF3333")
	return sb.String()
}

// statusColumnOrder is the left-to-right order of the state columns of the
// per-repository table: outcomes first, then the pipeline from scheduled to
// finished, then the states that never build.
var statusColumnOrder = []string{
	storage.StateSucceeded, storage.StateFailed, storage.StateUnresolvable, storage.StateBlocked,
	storage.StateBroken, storage.StateScheduled, storage.StateDispatching, storage.StateBuilding,
	storage.StateSigning, storage.StateFinished, storage.StateExcluded, storage.StateDisabled,
}

// writePerRepository prints one table of build units: a row per repository
// and architecture, a column per state that has units in any row, a TOTAL
// column and a TOTAL row.
func writePerRepository(sb *strings.Builder, rows []RepoCountsEntry) {
	if len(rows) == 0 {
		return
	}
	cols := []string{}
	for _, state := range statusColumnOrder {
		for _, r := range rows {
			if r.Counts[state] > 0 {
				cols = append(cols, state)
				break
			}
		}
	}
	header := append([]string{"REPO/ARCH"}, cols...)
	header = append(header, "TOTAL")
	data := make([][]string, 0, len(rows)+1)
	totals := make([]int, len(cols)+1)
	for _, r := range rows {
		line := []string{r.Repo + "/" + r.Arch}
		for i, state := range cols {
			line = append(line, cellCount(r.Counts[state]))
			totals[i] += r.Counts[state]
		}
		line = append(line, fmt.Sprintf("%d", r.TotalUnits))
		totals[len(cols)] += r.TotalUnits
		data = append(data, line)
	}
	last := []string{"TOTAL"}
	for _, n := range totals {
		last = append(last, fmt.Sprintf("%d", n))
	}
	data = append(data, last)
	sb.WriteString("\n" + formatTable(header, data) + "\n")
}

// cellCount renders a table count, a dash for zero.
func cellCount(n int) string {
	if n == 0 {
		return "-"
	}
	return fmt.Sprintf("%d", n)
}

// stateColors are the header colours of the state columns, matching the
// colours of the state samples below the table.
var stateColors = map[string]string{
	storage.StateSucceeded:    "#2ECC71",
	storage.StateFailed:       "#FF3333",
	storage.StateBroken:       "#FF3333",
	storage.StateUnresolvable: "#E5C07B",
	storage.StateBlocked:      "#C678DD",
	storage.StateScheduled:    "#00BFFF",
	storage.StateDispatching:  "#00BFFF",
	storage.StateBuilding:     "#00BFFF",
	storage.StateSigning:      "#00BFFF",
	storage.StateFinished:     "#2ECC71",
	storage.StateExcluded:     "#888888",
	storage.StateDisabled:     "#888888",
}

// formatTable renders a rounded table: the first column left aligned, the
// others right aligned, a bold coloured header and a bold last row of totals.
// Colours are dropped by lipgloss when stdout is not a terminal.
func formatTable(header []string, data [][]string) string {
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#666666"))
	t := table.New().
		Border(lipgloss.RoundedBorder()).
		BorderStyle(dim).
		BorderRow(true).
		Headers(header...).
		Rows(data...).
		StyleFunc(func(row, col int) lipgloss.Style {
			st := lipgloss.NewStyle().Padding(0, 1)
			if col > 0 {
				st = st.Align(lipgloss.Right)
			}
			switch {
			case row == table.HeaderRow:
				st = st.Bold(true)
				if c, ok := stateColors[header[col]]; ok {
					st = st.Foreground(lipgloss.Color(c))
				}
			case row == len(data)-1:
				st = st.Bold(true)
			case data[row][col] == "-":
				st = st.Foreground(lipgloss.Color("#666666"))
			case col > 0 && col < len(header)-1:
				if c, ok := stateColors[header[col]]; ok {
					st = st.Foreground(lipgloss.Color(c))
				}
			}
			return st
		})
	return t.String()
}

func writeRepositories(sb *strings.Builder, repos []RepoStateEntry) {
	if len(repos) == 0 {
		return
	}
	sb.WriteString("\n" + lipgloss.NewStyle().Bold(true).Render("Repositories:") + "\n")
	for _, r := range repos {
		line := fmt.Sprintf("%s/%s: %s", r.Repo, r.Arch, r.State)
		if r.Details != "" {
			line += " (" + firstLine(r.Details) + ")"
		}
		fmt.Fprintf(sb, "  • %s\n", line)
	}
}

func writeStateSample(sb *strings.Builder, res *ProjectStatusResult, view statusView, state, title, color string) {
	var lines []string
	total := 0
	for _, e := range res.Packages {
		if e.State != state {
			continue
		}
		total++
		if view.limit == 0 || len(lines) < view.limit {
			lines = append(lines, sampleLine(e, view.verbose))
		}
	}
	if total == 0 {
		return
	}
	sb.WriteString("\n" + lipgloss.NewStyle().Bold(true).Render(sampleTitle(title, len(lines), total)) + "\n")
	for _, l := range lines {
		first, rest, _ := strings.Cut(l, "\n")
		fmt.Fprintf(sb, "  • %s\n", lipgloss.NewStyle().Foreground(lipgloss.Color(color)).Render(first))
		if rest != "" {
			sb.WriteString(rest + "\n")
		}
	}
}

// sampleTitle names the list and, when it is cropped, how many packages it
// shows and how to see the rest.
func sampleTitle(title string, shown, total int) string {
	if shown < total {
		return fmt.Sprintf("%s (%d of %d shown; use --all or --limit N)", title, shown, total)
	}
	return fmt.Sprintf("%s (%d)", title, total)
}

// sampleLine is the entry of one package; with verbose the full reason of a
// blocked package follows on further lines.
func sampleLine(e PackageStateEntry, verbose bool) string {
	name := e.Package
	if e.Flavor != "" {
		name += ":" + e.Flavor
	}
	line := fmt.Sprintf("%s (%s/%s)", name, e.Repo, e.Arch)
	if e.State == "building" {
		line += " for " + (time.Duration(e.BuildingSeconds) * time.Second).String()
	}
	if e.Details != "" {
		line += ": " + firstLine(e.Details)
	}
	if verbose && e.Blocked != nil {
		line += "\n" + strings.Join(blockedLines(e.Blocked, "      "), "\n")
	}
	return line
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
