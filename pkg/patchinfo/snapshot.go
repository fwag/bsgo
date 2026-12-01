package patchinfo

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/openSUSE/bsgo/pkg/bininfo"
)

// SnapshotFile is the object name of the frozen binary list of a patchinfo
// unit next to its bininfo.json.
const SnapshotFile = "snapshot.json"

// UnitBinaries are the binaries one listed unit contributes.
type UnitBinaries struct {
	Unit     string            `json:"unit"`
	Binaries []bininfo.BinInfo `json:"binaries"`
}

// Snapshot is the frozen binary set of a patchinfo build (OBS
// .updateinfodata): the binaries of every listed unit as they were when the
// unit was first copied.
type Snapshot struct {
	// Tree is the git tree id of the patchinfo directory the build used.
	Tree string `json:"tree"`
	// Issued is the build time, epoch seconds.
	Issued int64 `json:"issued"`
	// Units are the listed units in listing order.
	Units []UnitBinaries `json:"units"`
	// Filtered are the names of binaries dropped by <binary> filters.
	Filtered []string `json:"filtered,omitempty"`
}

// ParseSnapshot decodes a snapshot.json.
func ParseSnapshot(data []byte) (*Snapshot, error) {
	var s Snapshot
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("decoding %s: %w", SnapshotFile, err)
	}
	return &s, nil
}

// Marshal encodes the snapshot deterministically.
func (s *Snapshot) Marshal() ([]byte, error) {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encoding %s: %w", SnapshotFile, err)
	}
	return append(data, '\n'), nil
}

// Has reports whether the snapshot holds the binaries of unit.
func (s *Snapshot) Has(unit string) bool {
	if s == nil {
		return false
	}
	return slices.ContainsFunc(s.Units, func(u UnitBinaries) bool { return u.Unit == unit })
}

// Binaries returns the frozen binaries of every unit, in listing order, a
// file name taken by an earlier unit skipped (OBS %donebins).
func (s *Snapshot) Binaries() []bininfo.BinInfo {
	var out []bininfo.BinInfo
	seen := map[string]bool{}
	for _, u := range s.Units {
		for _, b := range u.Binaries {
			if !seen[b.Filename] {
				seen[b.Filename] = true
				out = append(out, b)
			}
		}
	}
	return out
}

// NewUnits returns the listed units prev does not hold: the ones whose
// current binaries must be read.
func NewUnits(prev *Snapshot, listed []string) []string {
	var out []string
	for _, u := range listed {
		if !prev.Has(u) {
			out = append(out, u)
		}
	}
	return out
}

// Plan freezes the binaries (D3): a listed unit that prev holds keeps its old
// binaries, a new one takes its current binaries from current. The <binary>
// filter of the patchinfo drops other names and records them. A new unit
// without an entry in current is an error.
func Plan(prev *Snapshot, p *Patchinfo, listed []string, current map[string][]bininfo.BinInfo) (*Snapshot, error) {
	next := &Snapshot{}
	filtered := map[string]bool{}
	if prev != nil {
		for _, n := range prev.Filtered {
			filtered[n] = true
		}
	}
	for _, u := range listed {
		var bins []bininfo.BinInfo
		if prev.Has(u) {
			bins = prev.unit(u)
		} else {
			cur, ok := current[u]
			if !ok {
				return nil, fmt.Errorf("no binaries read for unit %s", u)
			}
			bins = cur
		}
		var kept []bininfo.BinInfo
		for _, b := range bins {
			if len(p.Binaries) > 0 && !slices.Contains(p.Binaries, b.Name) {
				filtered[b.Name] = true
				continue
			}
			kept = append(kept, b)
		}
		next.Units = append(next.Units, UnitBinaries{Unit: u, Binaries: kept})
	}
	for n := range filtered {
		next.Filtered = append(next.Filtered, n)
	}
	slices.Sort(next.Filtered)
	return next, nil
}

func (s *Snapshot) unit(unit string) []bininfo.BinInfo {
	for _, u := range s.Units {
		if u.Unit == unit {
			return u.Binaries
		}
	}
	return nil
}

// UpdateBinaries lists the snapshot's binaries as update packages, sorted by
// unit order then file name.
func (s *Snapshot) UpdateBinaries() []Binary {
	bins := s.Binaries()
	out := make([]Binary, 0, len(bins))
	for _, b := range bins {
		out = append(out, Binary{Name: b.Name, Epoch: b.Epoch, Version: b.Version, Release: b.Release, Arch: b.Arch, Filename: b.Filename})
	}
	return out
}
