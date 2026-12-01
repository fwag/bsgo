package publisher

import (
	"context"
	"fmt"
	"sort"

	"github.com/openSUSE/bsgo/pkg/manifest"
	"github.com/openSUSE/bsgo/pkg/patchinfo"
	"github.com/openSUSE/bsgo/pkg/scheduler/buildrepo"
	"github.com/openSUSE/bsgo/pkg/storage"
	"github.com/openSUSE/bsgo/pkg/updateinfo"
)

// PatchinfoStore is the part of storage.Store the patchinfo enrichment reads.
type PatchinfoStore interface {
	ListPackages(ctx context.Context, project string) ([]*manifest.PackageManifest, error)
	ListBuildStates(ctx context.Context, project string, filter storage.BuildStateFilter) ([]*storage.PackageBuildState, error)
}

// updateinfoFile is the object a patchinfo build writes next to its binaries.
const updateinfoFile = "updateinfo.xml"

// PatchinfoEnrichment returns the EnrichmentSource that publishes the
// patchinfos of a prpa: every succeeded patchinfo unit contributes the
// update of its updateinfo.xml and its frozen binaries. Updates come in unit
// name order (the order OBS lists :repo), and the digest of the updateinfo
// joins the repository state hash, so a changed patchinfo republishes.
func PatchinfoEnrichment(store PatchinfoStore, objects ObjectStore) EnrichmentSource {
	return func(ctx context.Context, p buildrepo.Prpa) (Enrichment, error) {
		units, err := succeededPatchinfos(ctx, store, p)
		if err != nil {
			return Enrichment{}, err
		}
		names := make([]string, 0, len(units))
		for n := range units {
			names = append(names, n)
		}
		sort.Strings(names)
		var enr Enrichment
		for _, n := range names {
			key := buildrepo.ArtifactPrefix(p, n) + updateinfoFile
			raw, err := objects.ReadObject(ctx, key)
			if err != nil {
				return Enrichment{}, fmt.Errorf("reading %s: %w", key, err)
			}
			ups, err := updateinfo.Unmarshal(raw)
			if err != nil {
				return Enrichment{}, fmt.Errorf("%s: %w", key, err)
			}
			enr.Updates = append(enr.Updates, ups...)
			enr.Patchinfos = append(enr.Patchinfos, n)
		}
		enr.StateDigest = patchinfo.StateDigest(units)
		return enr, nil
	}
}

// succeededPatchinfos maps every succeeded patchinfo unit of p to the digest
// of its updateinfo (the meta of its build).
func succeededPatchinfos(ctx context.Context, store PatchinfoStore, p buildrepo.Prpa) (map[string]string, error) {
	pkgs, err := store.ListPackages(ctx, p.Project)
	if err != nil {
		return nil, fmt.Errorf("listing packages of %s: %w", p.Project, err)
	}
	isPatchinfo := map[string]bool{}
	for _, pkg := range pkgs {
		if pkg.Patchinfo != nil {
			isPatchinfo[pkg.Package.Name] = true
		}
	}
	if len(isPatchinfo) == 0 {
		return nil, nil
	}
	rows, err := store.ListBuildStates(ctx, p.Project, storage.BuildStateFilter{Repo: p.Repo, Arch: p.Arch, State: storage.StateSucceeded})
	if err != nil {
		return nil, fmt.Errorf("listing build states of %s: %w", p, err)
	}
	out := map[string]string{}
	for _, r := range rows {
		if isPatchinfo[r.Package] && r.BuiltMeta != "" {
			out[r.Package] = r.BuiltMeta
		}
	}
	return out, nil
}
