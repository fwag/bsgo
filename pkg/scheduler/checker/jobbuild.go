package checker

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openSUSE/bsgo/pkg/solv"
	"github.com/openSUSE/bsgo/pkg/storage"
)

// newJob ports BSSched::BuildJob::create for one unit: it expands the full
// build environment, orders the bdeps with their preinstall/vminstall/
// runscripts/notmeta flags, allocates the release counters and assembles the
// JobSpec. The release number of the package revision is read first: a unit
// that waits for it is blocked before any expansion work is spent on it. A non-nil verdict means the job cannot be created.
func (ps *pass) newJob(u *unit, meta, explain string) (*JobSpec, *verdict) {
	rev, v := ps.revisionOf(u)
	if v != nil {
		return nil, v
	}
	build, err := ps.pool.GetBuild(ps.exp, u.info.Subpacks, ps.jobDeps(u))
	var ee *solv.ExpandError
	if errors.As(err, &ee) {
		return nil, &verdict{storage.StateUnresolvable, ee.Error()}
	}
	if err != nil {
		ps.fail(fmt.Errorf("expand build environment of %s: %w", u.name, err))
		return nil, &verdict{storage.StateBroken, err.Error()}
	}
	bdeps, v := ps.collectBdeps(u, build)
	if v != nil {
		return nil, v
	}
	attempt := attemptID(meta, ps.forcedAt(u))
	counters, err := ps.c.d.Store.NextBuildCounters(ps.ctx, storage.CounterKey{
		Project: ps.prpa.Project, Repo: ps.prpa.Repo, Arch: ps.prpa.Arch,
		Package: u.pkg, Flavor: u.flavor, SourceCommit: u.commit, Meta: attempt,
		CI: rev.Vrev, Versrel: versrel(u, rev.Vrev),
	})
	if err != nil {
		ps.fail(fmt.Errorf("allocate build counters of %s: %w", u.name, err))
		return nil, &verdict{storage.StateBroken, err.Error()}
	}
	spec := ps.jobSpec(u, meta, explain, attempt, counters, bdeps)
	spec.Versrel = versrel(u, counters.CI)
	return spec, nil
}

// jobDeps returns the dependencies the job's build root is expanded from:
// the direct ones followed by the recipe prereqs behind the
// --directdepsend-- marker (BSSched::BuildJob::create). File path prereqs
// need a FileProvides entry.
func (ps *pass) jobDeps(u *unit) []string {
	deps := u.buildDeps()
	var pre []string
	for _, p := range u.info.BuildPrereqs() {
		if !strings.HasPrefix(p, "/") || len(ps.sched.FileProvides[p]) > 0 {
			pre = append(pre, p)
		}
	}
	if len(pre) == 0 {
		return deps
	}
	return slices.Concat(deps, []string{"--directdepsend--"}, pre)
}

func (ps *pass) jobSpec(u *unit, meta, explain, attempt string, c storage.BuildCounters, bdeps []Bdep) *JobSpec {
	src := u.manifest.Source
	return &JobSpec{
		JobID:   ps.jobID(u, genAttempt(attempt, u.genDigest)),
		Project: ps.prpa.Project, Repo: ps.prpa.Repo, Arch: ps.prpa.Arch,
		Package: u.name, BasePackage: u.pkg, Flavor: u.flavor,
		SourceURL: src.Git, SourceCommit: u.commit, RecipeFile: u.recipeFile, Branch: src.Branch,
		BuildType: recipeType(u.recipeFile),
		Config:    ps.workerText,
		Bdeps:     bdeps,
		Archpath:  ps.archpath(),
		Release:   ps.release(recipeType(u.recipeFile), c.CI, c.B),
		CICnt:     c.CI, BCnt: c.B,
		DistURL:      "bsgo://" + ps.prpa.Project + "/" + ps.prpa.Repo + "/" + u.commit + "-" + u.name,
		GenBuildReqs: u.genDigest,
		Meta:         meta,
		Explain:      explain,
		Priority:     ps.priority(u),
		LogIdleLimit: ps.logIdleLimit(),
		Resources:    u.manifest.Resources,
		Constraints:  u.constraints,
	}
}

func recipeType(file string) string {
	if i := strings.LastIndexByte(file, '.'); i >= 0 {
		return file[i+1:]
	}
	return ""
}

// archpath is the --arch value, see archpath.
func (ps *pass) archpath() string { return archpath(ps.prpa.Arch, ps.sched.HostArch) }

func (ps *pass) logIdleLimit() int32 {
	n, err := strconv.ParseInt(ps.sched.BuildFlagsH["logidlelimit"], 10, 32)
	if err != nil || n < 0 {
		return 0
	}
	return int32(n)
}

func (ps *pass) fail(err error) {
	if ps.err == nil {
		ps.err = err
	}
}

// collectBdeps orders the bdeps like create(): preinstalls, vminstalls, the
// expanded dependencies, then the rest of the build environment.
func (ps *pass) collectBdeps(u *unit, build *solv.ExpansionResult) ([]Bdep, *verdict) {
	byName := map[string]solv.ResolvedPackage{}
	for _, p := range build.Packages {
		byName[p.Name] = p
	}
	pre, vm := ps.sched.Preinstall, ps.sched.Vminstall
	var missing []string
	for _, n := range append(append([]string(nil), pre...), vm...) {
		if _, ok := byName[n]; ok {
			continue
		}
		if p, ok := ps.pool.PackageByName(n); ok {
			byName[n] = p
		} else {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, &verdict{storage.StateUnresolvable, "missing pre/vminstalls: " + strings.Join(unique(missing), ", ")}
	}
	// Like OBS (BuildJob::create: unify(pdeps, vmdeps, edeps, bdeps)) the
	// meta expansion's packages join the job even when the build expansion
	// chose other providers; each is described by the expansion that
	// selected it, the build one first.
	for _, p := range u.edeps.Packages {
		if _, ok := byName[p.Name]; !ok {
			byName[p.Name] = p
		}
	}
	order := unique(concat(pre, vm, u.edeps.Names(), build.Names()))
	flags := ps.flagSets(u)
	out := make([]Bdep, 0, len(order))
	for _, n := range order {
		b, err := ps.bdep(byName[n], flags)
		if err != nil {
			return nil, &verdict{storage.StateBroken, err.Error()}
		}
		out = append(out, b)
	}
	return out, nil
}

func concat(lists ...[]string) []string {
	var out []string
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}

type flagSets struct {
	pre, vm, run, meta map[string]bool
}

func (ps *pass) flagSets(u *unit) flagSets {
	set := func(l []string) map[string]bool {
		m := make(map[string]bool, len(l))
		for _, s := range l {
			m[s] = true
		}
		return m
	}
	return flagSets{
		pre: set(ps.sched.Preinstall), vm: set(ps.sched.Vminstall),
		run: set(ps.sched.Runscripts), meta: set(u.edeps.Names()),
	}
}

// bdep describes one resolved package as a build dependency.
func (ps *pass) bdep(p solv.ResolvedPackage, f flagSets) (Bdep, error) {
	src, size, err := ps.source(p)
	if err != nil {
		return Bdep{}, err
	}
	epoch, version, release := splitEVR(p.EVR)
	return Bdep{
		Name: p.Name, Epoch: epoch, Version: version, Release: release, Arch: p.Arch,
		SHA256: p.SHA256, Size: size, Source: src,
		Preinstall: f.pre[p.Name], VMInstall: f.vm[p.Name], RunScripts: f.run[p.Name],
		NotMeta: !f.meta[p.Name],
	}, nil
}

// splitEVR splits "[epoch:]version-release".
func splitEVR(evr string) (epoch, version, release string) {
	if i := strings.IndexByte(evr, ':'); i >= 0 {
		epoch, evr = evr[:i], evr[i+1:]
	}
	if i := strings.LastIndexByte(evr, '-'); i >= 0 {
		return epoch, evr[:i], evr[i+1:]
	}
	return epoch, evr, ""
}

// source locates the binary of p: the S3 key in a build repository or the
// absolute URL in a DoD repository.
func (ps *pass) source(p solv.ResolvedPackage) (BdepSource, int64, error) {
	if p.SHA256 == "" {
		return BdepSource{}, 0, fmt.Errorf("no sha256 checksum for %q (%s, arch %s) from %s in its repository metadata",
			p.Name, p.EVR, p.Arch, ps.repoLabel(p.Repo))
	}
	if p.Repo < 0 || p.Repo >= len(ps.sources) {
		return BdepSource{}, 0, fmt.Errorf("package %s comes from an unknown repository", p.Name)
	}
	src := ps.sources[p.Repo]
	if src.index != nil {
		e, ok := src.index.Lookup(p.Name, p.EVR, p.Arch, p.SHA256)
		if !ok {
			return BdepSource{}, 0, fmt.Errorf("%s-%s.%s is not in build repository %s/%s",
				p.Name, p.EVR, p.Arch, src.elem.Project, src.elem.Repo)
		}
		return BdepSource{S3Key: e.Key}, e.Size, nil
	}
	if p.Location == "" {
		return BdepSource{}, 0, fmt.Errorf("no location for %s in repository %s", p.Name, src.url)
	}
	url := strings.TrimSuffix(src.url, "/") + "/" + strings.TrimPrefix(p.Location, "/")
	return BdepSource{URL: url}, 0, nil
}

// repoLabel names path repository i for diagnostics.
func (ps *pass) repoLabel(i int) string {
	if i < 0 || i >= len(ps.sources) {
		return fmt.Sprintf("unknown repository #%d", i)
	}
	e := ps.sources[i].elem
	return "repository " + e.Project + "/" + e.Repo
}

func (ps *pass) forcedAt(u *unit) (t time.Time) {
	ref := storage.UnitRef{Package: u.pkg, Flavor: u.flavor}
	for _, f := range ps.forced {
		if f.Applies(ps.prpa.Repo, ps.prpa.Arch, ref) && f.RequestedAt.After(t) {
			t = f.RequestedAt
		}
	}
	return t
}

// maxPriorityBoost caps the priority bonus for units many others wait for.
const maxPriorityBoost = 10000

// priority is the dispatch priority of the job of u: priorityOf the number of
// units that wait for it, plus the boost of a forced rebuild request. Like
// OBS ('needed' of BSSched::Checker create_rebuildpackage_needed, the number
// of units having it as build dependency) it counts dependents, but a member
// of a dependency cycle counts the dependents of the whole cycle: the cycle is
// not ready while any member is scheduled, so every unit blocked on the cycle
// waits for this job even though the preinstall edges that make it a
// dependency of those units are not part of the graph.
func (ps *pass) priority(u *unit) int32 {
	n := u.ndepend
	if g := u.group; g != nil && g.cyclic {
		n = max(n, g.ndepend)
	}
	return priorityOf(n) + ps.forceBoost(u)
}

// Boosts added to the priority of a unit with a forced rebuild request; the
// tier is that of the trigger (bsgo package trigger --priority). high exceeds
// maxPriorityBoost, so it outranks every computed priority; low adds nothing.
const (
	boostHigh = 2 * maxPriorityBoost
	boostMed  = maxPriorityBoost / 2
)

// forceBoost is the largest boost among the force requests covering u.
func (ps *pass) forceBoost(u *unit) (boost int32) {
	ref := storage.UnitRef{Package: u.pkg, Flavor: u.flavor}
	for _, f := range ps.forced {
		if f.Applies(ps.prpa.Repo, ps.prpa.Arch, ref) {
			boost = max(boost, boostOf(f.Priority))
		}
	}
	return boost
}

func boostOf(tier string) int32 {
	switch tier {
	case "high":
		return boostHigh
	case "med":
		return boostMed
	}
	return 0
}

// priorityOf is 50 plus the number of units that depend on the unit, capped.
func priorityOf(dependents int) int32 {
	if dependents >= maxPriorityBoost {
		return 50 + maxPriorityBoost
	}
	if dependents < 0 {
		return 50
	}
	return 50 + int32(dependents)
}
