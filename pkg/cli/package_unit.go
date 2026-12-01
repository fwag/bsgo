package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/openSUSE/bsgo/pkg/storage"
)

// resolveUnitState returns the build state row of one unit in one repository
// and architecture. An empty repo or arch matches any; more than one match is
// an error that lists the candidates, so the caller never guesses.
func resolveUnitState(ctx context.Context, store storage.Store, ref packageRef, repo, arch string) (*storage.PackageBuildState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	states, err := store.ListBuildStates(ctx, ref.Project, storage.BuildStateFilter{Repo: repo, Arch: arch})
	if err != nil {
		return nil, fmt.Errorf("failed listing build states: %w", err)
	}
	var matches []*storage.PackageBuildState
	for _, st := range states {
		if st.Package == ref.Package && st.Flavor == ref.Flavor {
			matches = append(matches, st)
		}
	}
	if len(matches) > 1 {
		matches = withJob(matches)
	}
	switch len(matches) {
	case 0:
		return nil, fmt.Errorf("no build state for %s/%s yet (matching the --repo and --arch filters)", ref.Project, ref.unit())
	case 1:
		return matches[0], nil
	}
	var cands []string
	for _, st := range matches {
		cands = append(cands, st.Repo+"/"+st.Arch)
	}
	return nil, fmt.Errorf("%s/%s is built in several places (%s): select one with --repo and --arch", ref.Project, ref.unit(), strings.Join(cands, ", "))
}

// withJob keeps the rows that have a job, so that an architecture where the
// unit is excluded (no job ever) does not make the choice ambiguous. When no
// row has a job, all rows are kept and the caller reports the ambiguity.
func withJob(rows []*storage.PackageBuildState) []*storage.PackageBuildState {
	var out []*storage.PackageBuildState
	for _, st := range rows {
		if st.JobID != "" {
			out = append(out, st)
		}
	}
	if len(out) == 0 {
		return rows
	}
	return out
}

// unitJobID returns the job of the unit's current or last build.
func unitJobID(st *storage.PackageBuildState, ref packageRef) (string, error) {
	if st.JobID == "" {
		return "", fmt.Errorf("%s/%s has no job yet in %s/%s (state: %s)", ref.Project, ref.unit(), st.Repo, st.Arch, st.State)
	}
	return st.JobID, nil
}

// jobRunning reports whether a unit state means its job has not ended.
func jobRunning(state string) bool {
	switch state {
	case storage.StateDispatching, storage.StateBuilding, storage.StateSigning:
		return true
	}
	return false
}
