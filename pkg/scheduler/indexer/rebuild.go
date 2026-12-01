package indexer

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/openSUSE/bsgo/pkg/bininfo"
	"github.com/openSUSE/bsgo/pkg/scheduler/buildrepo"
	"github.com/openSUSE/bsgo/pkg/solv"
)

// RebuildResult describes a full index rebuild.
type RebuildResult struct {
	Prpa         string `json:"prpa"`
	Units        int    `json:"units"`
	Binaries     int    `json:"binaries"`
	SolvBytes    int    `json:"solv_bytes"`
	EntriesBytes int    `json:"entries_bytes"`
	OldHash      string `json:"old_hash"`
	NewHash      string `json:"new_hash"`
	// Changed reports whether the rebuilt index differs from the current
	// one (NewHash != OldHash); for a dry run nothing is written.
	Changed bool `json:"changed"`
	DryRun  bool `json:"dry_run"`
	// KeptUnits lists the units of the current index that have no
	// bininfo.json among the rebuilt units (import units exported from other
	// architectures); their entries are carried over unchanged.
	KeptUnits []string `json:"kept_units"`
}

// UnitsFromKeys extracts the unit names of prpa p from the object keys below
// ArtifactPrefix that are a unit's bininfo.json. The result is sorted and
// holds artifact directory names, which Rebuild maps to units with UnitOfDir.
func UnitsFromKeys(p buildrepo.Prpa, keys []string) []string {
	prefix := strings.TrimSuffix(buildrepo.ArtifactPrefix(p, ""), "/")
	var units []string
	for _, k := range keys {
		rest, ok := strings.CutPrefix(k, prefix)
		if !ok {
			continue
		}
		unit, file, ok := strings.Cut(rest, "/")
		if ok && unit != "" && file == bininfo.FileName {
			units = append(units, unit)
		}
	}
	sort.Strings(units)
	return units
}

// Rebuild is the repair path: it recreates the index of p from scratch out of
// the bininfo.json of every unit in units instead of updating the current
// blob incrementally. It writes nothing when dryRun is set.
func (ix *Indexer) Rebuild(ctx context.Context, p buildrepo.Prpa, units []string, dryRun bool) (*RebuildResult, error) {
	if dryRun {
		res, _, _, _, err := ix.computeRebuild(ctx, p, units)
		if err != nil {
			return nil, err
		}
		res.DryRun = true
		return res, nil
	}
	var res *RebuildResult
	err := ix.withLease(ctx, p, func(ctx context.Context) error {
		var err error
		res, err = ix.publishRebuild(ctx, p, units)
		return err
	})
	if err != nil {
		return nil, err
	}
	if res.Changed && ix.Notify != nil {
		if err := ix.Notify.RepoChanged(ctx, p); err != nil {
			return res, fmt.Errorf("announce %s: %w", p, err)
		}
	}
	return res, nil
}

// publishRebuild computes the rebuilt index under the lease and moves the
// pointer from the index it was computed against; when an integration got in
// between, the rebuild is computed again on top of the new current index.
func (ix *Indexer) publishRebuild(ctx context.Context, p buildrepo.Prpa, units []string) (*RebuildResult, error) {
	var res *RebuildResult
	_, err := ix.retryMoved(p, func() (bool, error) {
		r, cur, blob, entries, err := ix.computeRebuild(ctx, p, units)
		if err != nil {
			return false, err
		}
		res = r
		res.Changed, err = ix.publish(ctx, p, cur, blob, entries)
		return res.Changed, err
	})
	return res, err
}

// computeRebuild rebuilds the index of p from the bininfo.json of units and
// carries over the kept units of the current index, which it returns along
// with the new blob and entries.
func (ix *Indexer) computeRebuild(ctx context.Context, p buildrepo.Prpa, units []string) (*RebuildResult, *buildrepo.Index, []byte, []buildrepo.Entry, error) {
	cur, err := ix.Reader.Index(ctx, p)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	bins, entries, err := ix.collectUnits(ctx, p, units)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	kbins, kentries, kept, err := ix.collectKept(ctx, cur.Entries, units)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	bins, entries = append(bins, kbins...), append(entries, kentries...)
	blob, err := solv.BuildUnitSolv(p.Arch, bins)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("index %s: %w", p, err)
	}
	raw, err := buildrepo.EncodeEntries(entries)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	res := &RebuildResult{
		Prpa: p.String(), Units: len(units) + len(kept), Binaries: len(entries),
		SolvBytes: len(blob), EntriesBytes: len(raw), NewHash: buildrepo.ContentHash(blob, raw),
		OldHash: cur.Hash, KeptUnits: kept,
	}
	res.Changed = res.NewHash != res.OldHash
	return res, cur, blob, entries, nil
}

// collectKept returns the binaries and entries of the units in cur that are
// not in rebuilt: import units, whose binaries were exported by a build of
// another architecture and have no bininfo.json below this prpa. Their
// dependency data comes from the bininfo.json next to the RPM they point at;
// the entries are kept as they are. The unit names are returned sorted.
func (ix *Indexer) collectKept(ctx context.Context, cur []buildrepo.Entry, rebuilt []string) ([]solv.UnitBinary, []buildrepo.Entry, []string, error) {
	done := make(map[string]bool, len(rebuilt))
	for _, d := range rebuilt {
		done[UnitOfDir(d)] = true
	}
	byDir := map[string][]buildrepo.Entry{}
	units := map[string]bool{}
	for _, e := range cur {
		if done[e.Unit] {
			continue
		}
		units[e.Unit] = true
		dir := path.Dir(e.Key)
		byDir[dir] = append(byDir[dir], e)
	}
	var bins []solv.UnitBinary
	var entries []buildrepo.Entry
	for dir, es := range byDir {
		raw, err := ix.Blobs.GetObject(ctx, dir+"/"+bininfo.FileName)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("reading %s/%s for kept unit %s: %w", dir, bininfo.FileName, es[0].Unit, err)
		}
		list, err := bininfo.Unmarshal(raw)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("%s/%s: %w", dir, bininfo.FileName, err)
		}
		for _, e := range es {
			b, ok := findBinary(list, e)
			if !ok {
				return nil, nil, nil, fmt.Errorf("%s/%s does not list %s of kept unit %s", dir, bininfo.FileName, e.Filename(), e.Unit)
			}
			bins = append(bins, solv.UnitBinary{Unit: e.Unit, BinInfo: b})
			entries = append(entries, e)
		}
	}
	kept := make([]string, 0, len(units))
	for u := range units {
		kept = append(kept, u)
	}
	sort.Strings(kept)
	return bins, entries, kept, nil
}

func findBinary(list []bininfo.BinInfo, e buildrepo.Entry) (bininfo.BinInfo, bool) {
	for _, b := range list {
		if b.Filename == e.Filename() && b.SHA256 == e.SHA256 {
			return b, true
		}
	}
	return bininfo.BinInfo{}, false
}

// UnitOfDir returns the unit that uploaded into the artifact directory dir.
// The worker names the directory of a flavored unit "<pkg>:<flavor>:<flavor>"
// (the flavor is appended to a package name that already carries it), while
// the index calls the unit "<pkg>:<flavor>".
func UnitOfDir(dir string) string {
	parts := strings.Split(dir, ":")
	if len(parts) == 3 && parts[1] == parts[2] {
		return parts[0] + ":" + parts[1]
	}
	return dir
}

// collectUnits reads the bininfo.json of each artifact directory and returns
// the binaries that belong into the build repository, attributed to the unit
// the directory belongs to.
func (ix *Indexer) collectUnits(ctx context.Context, p buildrepo.Prpa, dirs []string) ([]solv.UnitBinary, []buildrepo.Entry, error) {
	var bins []solv.UnitBinary
	var entries []buildrepo.Entry
	for _, dir := range dirs {
		unit := UnitOfDir(dir)
		prefix := buildrepo.ArtifactPrefix(p, dir)
		raw, err := ix.Blobs.GetObject(ctx, prefix+bininfo.FileName)
		if err != nil {
			return nil, nil, fmt.Errorf("reading %s%s: %w", prefix, bininfo.FileName, err)
		}
		list, err := bininfo.Unmarshal(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("%s%s: %w", prefix, bininfo.FileName, err)
		}
		for _, b := range list {
			if !buildrepo.UseForBuild(b) {
				continue
			}
			bins = append(bins, solv.UnitBinary{Unit: unit, BinInfo: b})
			entries = append(entries, buildrepo.NewEntry(unit, prefix+b.Filename, b))
		}
	}
	return bins, entries, nil
}
