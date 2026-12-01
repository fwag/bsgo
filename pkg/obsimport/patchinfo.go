package obsimport

import (
	"context"
	"fmt"
	"strings"

	"github.com/openSUSE/bsgo/pkg/manifest"
	"github.com/openSUSE/bsgo/pkg/patchinfo"
)

// obsinfoFile is the only file besides _patchinfo a patchinfo directory may
// hold (bs_srcserver:750-753).
const obsinfoFile = "_scmsync.obsinfo"

// PatchinfoPackage reads the patchinfo directory dir of the superproject at
// the ref and returns its package manifest (plan 08 §5.1): the verbatim
// _patchinfo, the git tree id of the directory as source identity, no recipe
// and no pinned commit. gitURL is the URL of the project repository
// (source.git) and branch its optional branch. The patchinfo is parsed and
// verified; a bad one is an error.
func (g *GitSource) PatchinfoPackage(ctx context.Context, dir, gitURL, branch string) (*manifest.PackageManifest, error) {
	if dir == "" || strings.ContainsAny(dir, "/\\") || strings.Contains(dir, "..") || strings.HasPrefix(dir, "-") {
		return nil, fmt.Errorf("invalid patchinfo directory %q: want a top-level directory name", dir)
	}
	tree, err := g.git(ctx, "rev-parse", "--verify", "--quiet", g.Ref+":"+dir)
	if err != nil {
		return nil, fmt.Errorf("%s has no directory %q: %w", g.Ref, dir, err)
	}
	listing, err := g.git(ctx, "ls-tree", "--name-only", g.Ref+":"+dir)
	if err != nil {
		return nil, err
	}
	if err := checkPatchinfoFiles(dir, strings.Fields(string(listing))); err != nil {
		return nil, err
	}
	raw, err := g.git(ctx, "show", g.Ref+":"+dir+"/"+patchinfo.File)
	if err != nil {
		return nil, err
	}
	if _, err := patchinfo.Parse(raw); err != nil {
		return nil, fmt.Errorf("bad patchinfo %s: %w", dir, err)
	}
	return &manifest.PackageManifest{
		SchemaVersion: "v1",
		Package:       manifest.PackageInfo{Name: dir},
		Source:        manifest.PackageSource{Git: gitURL, Branch: branch},
		Build:         manifest.PackageBuild{Enabled: true},
		Patchinfo:     &manifest.Patchinfo{Tree: strings.TrimSpace(string(tree)), Path: dir, XML: string(raw)},
	}, nil
}

func checkPatchinfoFiles(dir string, files []string) error {
	found := false
	for _, f := range files {
		switch f {
		case patchinfo.File:
			found = true
		case obsinfoFile:
		default:
			return fmt.Errorf("%s is not a patchinfo: unexpected file %q", dir, f)
		}
	}
	if !found {
		return fmt.Errorf("%s has no %s", dir, patchinfo.File)
	}
	return nil
}
