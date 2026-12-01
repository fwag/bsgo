package checker

import (
	"context"
	"fmt"
	"sort"

	"github.com/openSUSE/bsgo/pkg/manifest"
	"github.com/openSUSE/bsgo/pkg/patchinfo"
	"github.com/openSUSE/bsgo/pkg/storage"
)

// PatchinfoBuilder builds the updateinfo of a patchinfo unit on the server,
// without a worker (OBS builds patchinfos inside the scheduler). It copies the
// binaries of the listed units into the unit's artifact prefix, writes the
// updateinfo and announces the changed repository. Build must be idempotent.
type PatchinfoBuilder interface {
	Build(ctx context.Context, req patchinfo.BuildRequest) (patchinfo.BuildResult, error)
}

// patchinfoUnit returns the unit of a patchinfo package: no recipe, no pool,
// no dependencies; its source identity is the tree id of its directory. A
// patchinfo that does not parse is broken like in OBS.
func (ps *pass) patchinfoUnit(pkg *manifest.PackageManifest) []*unit {
	pi, err := patchinfo.Parse([]byte(pkg.Patchinfo.XML))
	if err != nil {
		return []*unit{{
			name: pkg.Package.Name, pkg: pkg.Package.Name, manifest: pkg, commit: pkg.Patchinfo.Tree,
			fixed: &verdict{storage.StateBroken, "bad patchinfo: " + err.Error()},
		}}
	}
	return []*unit{{name: pkg.Package.Name, pkg: pkg.Package.Name, manifest: pkg, commit: pkg.Patchinfo.Tree, patch: pi}}
}

// decidePatchinfos decides the patchinfo units after every other unit of the
// pass, so they see the states decided in it (BSSched::Checker moves patchinfos
// to the end of the package order).
func (ps *pass) decidePatchinfos() {
	var members map[string]patchinfo.Member
	var candidates []string
	for _, u := range ps.units {
		if u.patch == nil {
			continue
		}
		if members == nil {
			members, candidates = ps.patchinfoMembers()
		}
		ps.decidePatchinfo(u, members, candidates)
	}
}

// patchinfoMembers describes the non patchinfo units for patchinfo.Check.
func (ps *pass) patchinfoMembers() (map[string]patchinfo.Member, []string) {
	members := map[string]patchinfo.Member{}
	var names []string
	for _, u := range ps.units {
		if u.patch != nil || ps.isPatchinfoPackage(u) {
			continue
		}
		members[u.name] = patchinfo.Member{State: ps.out.state[u], HasBinaries: len(ps.own[u.name]) > 0}
		names = append(names, u.name)
	}
	sort.Strings(names)
	return members, names
}

func (ps *pass) isPatchinfoPackage(u *unit) bool {
	return u.manifest != nil && u.manifest.Patchinfo != nil
}

// decidePatchinfo maps the verdict of patchinfo.Check onto a decision. A unit
// that must be built is built after the decisions are final (see
// buildPatchinfos); it is recorded as scheduled until then.
func (ps *pass) decidePatchinfo(u *unit, members map[string]patchinfo.Member, candidates []string) {
	row := ps.row(u)
	forced := ps.isForced(u)
	failed := !forced && row != nil && row.State == storage.StateFailed && row.SourceCommit == u.commit
	built := !forced && row != nil && row.BuiltCommit == u.commit && row.BuiltMeta != ""
	v := patchinfo.Check(patchinfo.CheckInput{
		Patchinfo: u.patch, Members: members, Candidates: candidates, Unchanged: built || failed,
	})
	switch v.Action {
	case patchinfo.ActionDone:
		ps.keepPatchinfo(u, row, failed)
	case patchinfo.ActionBlocked:
		ps.setBlocked(u, patchinfoBlocked(v.Blocked))
	case patchinfo.ActionBuild:
		d := ps.setDecision(u, storage.StateScheduled, "patchinfo build")
		d.patchBuild = &patchinfo.BuildRequest{
			Project: ps.prpa.Project, Repo: ps.prpa.Repo, Arch: ps.prpa.Arch,
			Unit: u.name, Tree: u.commit, Patchinfo: u.patch, Listed: v.Listed,
		}
	default:
		ps.setDecision(u, v.Action, v.Details)
	}
}

// keepPatchinfo records the result of the last build of the current source,
// like keepLocal: a succeeded unit carries the meta (here the digest of its
// updateinfo) and commit (the tree) it was built with.
func (ps *pass) keepPatchinfo(u *unit, row *storage.PackageBuildState, failed bool) {
	if failed {
		ps.out.add(&decision{unit: u, state: storage.StateFailed, details: row.Details})
		return
	}
	d := ps.setDecision(u, storage.StateSucceeded, "")
	d.meta, d.commit = row.BuiltMeta, row.BuiltCommit
}

func patchinfoBlocked(b []patchinfo.Blocker) *storage.BlockedReason {
	r := &storage.BlockedReason{}
	for _, x := range b {
		r.Producers = append(r.Producers, storage.BlockedProducer{Unit: x.Unit, State: x.State})
	}
	sortProducers(r.Producers)
	return r
}

// buildPatchinfos builds the decided patchinfo units (D4: inline in the
// checker, one after the other) and completes their decisions. A build error
// leaves the unit blocked with the error, and the pass is repeated.
func (ps *pass) buildPatchinfos() {
	for _, d := range ps.out.list {
		if d.patchBuild == nil {
			continue
		}
		d.patchBuild.Now = ps.c.d.Now()
		res, err := ps.runPatchinfoBuild(*d.patchBuild)
		d.rewrite = true
		if err != nil {
			d.state, d.details = storage.StateBlocked, "patchinfo build failed: "+err.Error()
			ps.out.state[d.unit] = d.state
			ps.out.notready[d.unit] = true
			ps.noteRetry(sourceRetry)
			ps.log(fmt.Sprintf("patchinfo %s: %v", d.unit.name, err))
			continue
		}
		d.state, d.details = storage.StateSucceeded, ""
		d.meta, d.commit = res.Digest, d.unit.commit
		ps.out.state[d.unit] = d.state
		d.built = true
	}
}

func (ps *pass) runPatchinfoBuild(req patchinfo.BuildRequest) (patchinfo.BuildResult, error) {
	b := ps.c.d.Patchinfo
	if b == nil {
		return patchinfo.BuildResult{}, fmt.Errorf("no patchinfo builder configured")
	}
	return b.Build(ps.ctx, req)
}

// updateinfoDigest is the digest of the updateinfo of the patchinfos that
// succeeded in this pass (patchinfo.StateDigest).
func (ps *pass) updateinfoDigest() string {
	infos := map[string]string{}
	for _, d := range ps.out.list {
		if d.unit.patch != nil && d.state == storage.StateSucceeded && d.meta != "" {
			infos[d.unit.name] = d.meta
		}
	}
	return patchinfo.StateDigest(infos)
}
