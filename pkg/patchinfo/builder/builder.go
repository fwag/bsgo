// Package builder builds patchinfo units on the server, without a worker
// (BSSched::BuildJob::Patchinfo build): it freezes the binaries of the listed
// units by copying them inside the object store into the patchinfo unit's
// artifact prefix and writes the updateinfo of the update next to them.
package builder

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"strings"

	"github.com/openSUSE/bsgo/pkg/bininfo"
	"github.com/openSUSE/bsgo/pkg/patchinfo"
	"github.com/openSUSE/bsgo/pkg/scheduler/buildrepo"
)

// File names a build writes below the unit prefix next to bininfo.json and
// the copied RPMs.
const (
	UpdateinfoFile = "updateinfo.xml"
	LogFile        = "build.log"
)

// Store is the object storage of the artifacts.
type Store interface {
	GetObject(ctx context.Context, key string) ([]byte, error)
	PutObject(ctx context.Context, key string, data []byte) error
	// CopyObject copies inside the store without moving data through the
	// caller.
	CopyObject(ctx context.Context, srcKey, dstKey string) error
	ListKeys(ctx context.Context, prefix string) ([]string, error)
	DeleteObject(ctx context.Context, key string) error
}

// Builder implements the checker's PatchinfoBuilder.
type Builder struct {
	Store Store
	// Trackers are the issue trackers of the references; nil selects
	// patchinfo.DefaultTrackers.
	Trackers map[string]patchinfo.Tracker
	// Notify announces a changed repository so the publisher runs; may be nil.
	Notify func(ctx context.Context, p buildrepo.Prpa) error
}

// Build writes the artifacts of one patchinfo unit. It is idempotent: copies
// that exist are kept, and a unit that the previous snapshot holds keeps the
// binaries it was first built with (D3).
func (b *Builder) Build(ctx context.Context, req patchinfo.BuildRequest) (patchinfo.BuildResult, error) {
	prpa := buildrepo.Prpa{Project: req.Project, Repo: req.Repo, Arch: req.Arch}
	prefix := buildrepo.ArtifactPrefix(prpa, req.Unit)
	existing, err := b.Store.ListKeys(ctx, prefix)
	if err != nil {
		return patchinfo.BuildResult{}, fmt.Errorf("listing %s: %w", prefix, err)
	}
	prev, err := b.previous(ctx, prefix, existing)
	if err != nil {
		return patchinfo.BuildResult{}, err
	}
	current, err := b.currentBinaries(ctx, prpa, patchinfo.NewUnits(prev, req.Listed))
	if err != nil {
		return patchinfo.BuildResult{}, err
	}
	snap, err := patchinfo.Plan(prev, req.Patchinfo, req.Listed, current)
	if err != nil {
		return patchinfo.BuildResult{}, err
	}
	snap.Tree, snap.Issued = req.Tree, req.Now.Unix()
	if err := b.copyBinaries(ctx, prpa, prefix, prev, snap, existing); err != nil {
		return patchinfo.BuildResult{}, err
	}
	digest, err := b.writeMetadata(ctx, req, prefix, snap)
	if err != nil {
		return patchinfo.BuildResult{}, err
	}
	if err := b.deleteStale(ctx, prefix, snap, existing); err != nil {
		return patchinfo.BuildResult{}, err
	}
	if b.Notify != nil {
		if err := b.Notify(ctx, prpa); err != nil {
			return patchinfo.BuildResult{}, fmt.Errorf("announcing %s: %w", prpa, err)
		}
	}
	return patchinfo.BuildResult{Digest: digest}, nil
}

func contains(keys []string, key string) bool {
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}

// previous reads the snapshot of the last build, nil when there is none.
func (b *Builder) previous(ctx context.Context, prefix string, existing []string) (*patchinfo.Snapshot, error) {
	key := prefix + patchinfo.SnapshotFile
	if !contains(existing, key) {
		return nil, nil
	}
	data, err := b.Store.GetObject(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", key, err)
	}
	return patchinfo.ParseSnapshot(data)
}

// currentBinaries reads the bininfo.json of the units that are copied for the
// first time.
func (b *Builder) currentBinaries(ctx context.Context, prpa buildrepo.Prpa, units []string) (map[string][]bininfo.BinInfo, error) {
	current := map[string][]bininfo.BinInfo{}
	for _, u := range units {
		key := buildrepo.ArtifactPrefix(prpa, u) + bininfo.FileName
		data, err := b.Store.GetObject(ctx, key)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", key, err)
		}
		list, err := bininfo.Unmarshal(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		current[u] = list
	}
	return current, nil
}

// copyBinaries copies the binaries of the units that are new to the snapshot
// into the patchinfo prefix; a file that is already there is kept.
func (b *Builder) copyBinaries(ctx context.Context, prpa buildrepo.Prpa, prefix string, prev, snap *patchinfo.Snapshot, existing []string) error {
	for _, u := range snap.Units {
		src := buildrepo.ArtifactPrefix(prpa, u.Unit)
		for _, bin := range u.Binaries {
			if err := validFile(bin.Filename); err != nil {
				return err
			}
			if prev.Has(u.Unit) || contains(existing, prefix+bin.Filename) {
				continue
			}
			if err := b.Store.CopyObject(ctx, src+bin.Filename, prefix+bin.Filename); err != nil {
				return fmt.Errorf("copying %s: %w", bin.Filename, err)
			}
		}
	}
	return nil
}

func validFile(name string) error {
	if name == "" || name != path.Base(name) || strings.HasPrefix(name, ".") {
		return fmt.Errorf("invalid binary file name %q", name)
	}
	return nil
}

// writeMetadata writes bininfo.json, updateinfo.xml, build.log and last
// snapshot.json (the file whose presence marks a build as complete) and
// returns the digest of the updateinfo.
func (b *Builder) writeMetadata(ctx context.Context, req patchinfo.BuildRequest, prefix string, snap *patchinfo.Snapshot) (string, error) {
	bi, err := bininfo.Marshal(snap.Binaries())
	if err != nil {
		return "", err
	}
	xml := patchinfo.Render(req.Patchinfo, snap.UpdateBinaries(), patchinfo.Params{
		Project: req.Project, Repo: req.Repo, Package: req.Unit, Issued: req.Now.UTC(), Trackers: b.Trackers,
	})
	sj, err := snap.Marshal()
	if err != nil {
		return "", err
	}
	log := "update built succeeded " + req.Now.UTC().Format("2006-01-02T15:04:05Z") + "\n"
	for _, f := range []struct {
		name string
		data []byte
	}{{bininfo.FileName, bi}, {UpdateinfoFile, xml}, {LogFile, []byte(log)}, {patchinfo.SnapshotFile, sj}} {
		if err := b.Store.PutObject(ctx, prefix+f.name, f.data); err != nil {
			return "", fmt.Errorf("writing %s%s: %w", prefix, f.name, err)
		}
	}
	sum := sha256.Sum256(xml)
	return hex.EncodeToString(sum[:]), nil
}

// deleteStale removes the copies of binaries that the snapshot no longer holds.
func (b *Builder) deleteStale(ctx context.Context, prefix string, snap *patchinfo.Snapshot, existing []string) error {
	keep := map[string]bool{}
	for _, bin := range snap.Binaries() {
		keep[prefix+bin.Filename] = true
	}
	for _, k := range existing {
		if path.Ext(k) == ".rpm" && !keep[k] {
			if err := b.Store.DeleteObject(ctx, k); err != nil {
				return fmt.Errorf("deleting %s: %w", k, err)
			}
		}
	}
	return nil
}
