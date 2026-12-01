package patchinfo

import (
	"sort"
	"strings"

	"github.com/openSUSE/bsgo/pkg/storage"
)

// Actions a patchinfo check can decide.
const (
	ActionBuild    = "build"
	ActionDone     = "done"
	ActionExcluded = "excluded"
	ActionBlocked  = "blocked"
	ActionBroken   = "broken"
)

// Member is a package unit of the project as seen by a patchinfo check.
type Member struct {
	// State is the build state decided for the unit in this pass.
	State string
	// HasBinaries reports that the unit has binaries in the build repository.
	HasBinaries bool
}

// CheckInput is everything Check needs.
type CheckInput struct {
	Patchinfo *Patchinfo
	// Members are the units of the project by name, patchinfos excluded.
	Members map[string]Member
	// Candidates are the names of the units a patchinfo without <package>
	// covers: every unit that is no patchinfo (and, in OBS, no aggregate).
	Candidates []string
	// Unchanged reports that the last build of this patchinfo was made from
	// its current source: a local patchinfo is built again only when its own
	// source changes, never because a listed package was rebuilt.
	Unchanged bool
}

// Blocker is a listed unit that keeps the patchinfo from being built.
type Blocker struct {
	Unit  string
	State string
}

// Verdict is the decision for a patchinfo unit.
type Verdict struct {
	// Action is one of the Action constants.
	Action string
	// Details is the OBS wording of the reason (empty for build and done).
	Details string
	// Blocked lists the blocking units for ActionBlocked.
	Blocked []Blocker
	// Listed are the units whose binaries are copied, for ActionBuild.
	Listed []string
}

// Check ports BSSched::BuildJob::Patchinfo::check for the patchinfo type
// "local" with seperate_build_arch, the only one bsgo builds (plan 08).
func Check(in CheckInput) Verdict {
	if v := checkSupported(in.Patchinfo); v != nil {
		return *v
	}
	names := in.Patchinfo.Packages
	if len(names) == 0 {
		names = in.Candidates
	}
	if len(names) == 0 {
		return Verdict{Action: ActionBroken, Details: "no packages found"}
	}
	var missing []string
	for _, n := range names {
		if _, ok := in.Members[n]; !ok {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return Verdict{Action: ActionBroken, Details: "missing packages: " + strings.Join(missing, ", ")}
	}
	if in.Unchanged {
		return Verdict{Action: ActionDone}
	}
	return checkMembers(names, in.Members)
}

// checkSupported returns the broken verdict of a patchinfo bsgo cannot
// build, or nil.
func checkSupported(p *Patchinfo) *Verdict {
	broken := func(why string) *Verdict { return &Verdict{Action: ActionBroken, Details: why} }
	switch {
	case p.SeperateBuildArch == nil:
		return broken("patchinfo without seperate_build_arch is not supported (plan 08)")
	case len(p.ReleaseTargets) > 0:
		return broken("patchinfo releasetarget is not supported (plan 08)")
	case p.Stopped != nil:
		return broken("patchinfo is stopped: " + *p.Stopped)
	case p.Category == "":
		return broken("patchinfo lacks category")
	case p.Category == "ptf":
		return broken("patchinfo category ptf is not supported (plan 08)")
	}
	return nil
}

// checkMembers is the per package loop of the OBS check: excluded units are
// skipped, units that are not done block, the rest is copied.
func checkMembers(names []string, members map[string]Member) Verdict {
	var listed []string
	var blocked []Blocker
	enabled := false
	for _, n := range names {
		m := members[n]
		switch m.State {
		case storage.StateExcluded:
			continue
		case storage.StateDisabled:
			if m.HasBinaries {
				listed = append(listed, n)
			}
			continue
		case storage.StateSucceeded:
			enabled = true
			if m.HasBinaries {
				listed = append(listed, n)
			}
		default:
			blocked = append(blocked, Blocker{Unit: n, State: m.State})
		}
	}
	switch {
	case len(blocked) > 0:
		return Verdict{Action: ActionBlocked, Blocked: blocked, Details: blockedText(blocked)}
	case !enabled:
		return Verdict{Action: ActionExcluded, Details: "no package enabled"}
	case len(listed) == 0:
		return Verdict{Action: ActionBroken, Details: "no binaries found"}
	}
	return Verdict{Action: ActionBuild, Listed: listed}
}

// blockedText is the OBS wording: the first blockers, then "...".
func blockedText(b []Blocker) string {
	const limit = 10
	var parts []string
	for i, x := range b {
		if i == limit {
			parts = append(parts, "...")
			break
		}
		parts = append(parts, x.Unit+" ("+x.State+")")
	}
	return strings.Join(parts, ", ")
}
