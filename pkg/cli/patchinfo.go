package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/openSUSE/bsgo/pkg/obsimport"
	"github.com/openSUSE/bsgo/pkg/patchinfo"
	"github.com/openSUSE/bsgo/pkg/storage"
	"github.com/spf13/cobra"
)

func newPatchinfoCmd(store storage.Store, opts *OutputOptions, open ObjectReaderOpener) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "patchinfo",
		Short: "Add, list and show OBS patchinfos (updateinfo sources)",
		Long: `A patchinfo is an OBS package that holds a _patchinfo file instead of sources
(plan 08). The scheduler builds it server-side, after all normal packages of the
repository: it freezes the binaries of the packages it lists and writes the
updateinfo.xml entry of the update. The publisher merges the entries of all
succeeded patchinfos into repodata/updateinfo.xml.

A project import never creates patchinfos unless asked; use "patchinfo add".`,
	}
	cmd.AddCommand(newPatchinfoAddCmd(store, opts))
	cmd.AddCommand(newPatchinfoListCmd(store, opts))
	cmd.AddCommand(newPatchinfoShowCmd(store, opts, open))
	return cmd
}

const patchinfoAddLong = `Add one patchinfo directory of an OBS project git (for example SUSE:SLFO:1.2 in
products/SLFO) to a project that was already applied.

Only git plumbing is used on --repo (rev-parse, ls-tree, show). The package is named
after the directory and carries the verbatim _patchinfo and the git tree id of the
directory (its source identity: a changed _patchinfo gives a new tree, and the
patchinfo is built again). It is parsed and verified first; an invalid patchinfo, or a
directory with other files than _patchinfo, is refused.

The command only upserts the one package manifest. The project manifest (and for
SLFO the injected/obs-binaries dependency that ~/bin/slfo-import.sh re-adds) is not
touched, and "project apply" does not remove patchinfo packages. Without --yes
nothing is modified (use --dry-run to see the result).

Packages are the project's own packages: --git-url is the project repository (default:
origin remote of --repo).`

const patchinfoAddExample = `  # Preview, then add, the open-vm-tools security update (incident 158)
  bsgo patchinfo add SUSE:SLFO:1.2 patchinfo.20251006123844251143.90520734224245 \
    --repo ~/Devel/packages/SLFO --ref bsgo-bootstrap --git-url https://src.opensuse.org/products/SLFO.git --dry-run
  bsgo patchinfo add SUSE:SLFO:1.2 patchinfo.20251006123844251143.90520734224245 \
    --repo ~/Devel/packages/SLFO --ref bsgo-bootstrap --git-url https://src.opensuse.org/products/SLFO.git --yes --json`

type patchinfoAddFlags struct {
	repo, ref, gitURL, branch string
	yes, dryRun               bool
}

type patchinfoAddOutput struct {
	Project  string   `json:"project"`
	Package  string   `json:"package"`
	Tree     string   `json:"tree"`
	Git      string   `json:"git"`
	Incident string   `json:"incident"`
	Category string   `json:"category"`
	Packages []string `json:"packages"`
	DryRun   bool     `json:"dry_run"`
}

func newPatchinfoAddCmd(store storage.Store, opts *OutputOptions) *cobra.Command {
	var f patchinfoAddFlags
	cmd := &cobra.Command{
		Use:     "add <project> <directory> --repo <git-dir> --ref <ref> [--yes | --dry-run]",
		Short:   "Add one patchinfo directory of a project git to a project",
		Long:    patchinfoAddLong,
		Example: patchinfoAddExample,
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !f.yes && !f.dryRun {
				return errors.New("refusing to modify the project without --yes (or use --dry-run)")
			}
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			out, err := addPatchinfo(ctx, store, args[0], args[1], &f)
			if err != nil {
				return err
			}
			return renderPatchinfoAdd(cmd.OutOrStdout(), cmd.ErrOrStderr(), out, *opts)
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.repo, "repo", "", "git directory of the project repository (required)")
	fl.StringVar(&f.ref, "ref", "", "branch or commit to read, for example bsgo-bootstrap (required)")
	fl.StringVar(&f.gitURL, "git-url", "", "URL of the project repository (default: origin remote of --repo)")
	fl.StringVar(&f.branch, "branch", "", "branch of the project repository (default: unset)")
	fl.BoolVarP(&f.yes, "yes", "y", false, "confirm the modification")
	fl.BoolVar(&f.dryRun, "dry-run", false, "report what would be added, store nothing")
	_ = cmd.MarkFlagRequired("repo")
	_ = cmd.MarkFlagRequired("ref")
	return cmd
}

func addPatchinfo(ctx context.Context, store storage.Store, project, dir string, f *patchinfoAddFlags) (*patchinfoAddOutput, error) {
	if _, err := store.GetProject(ctx, project); err != nil {
		return nil, fmt.Errorf("project %q not found: %w", project, err)
	}
	src := &obsimport.GitSource{Dir: f.repo, Ref: f.ref}
	gitURL := f.gitURL
	if gitURL == "" {
		if gitURL = src.RemoteURL(ctx); gitURL == "" {
			return nil, errors.New("--repo has no origin remote; pass --git-url")
		}
	}
	pkg, err := src.PatchinfoPackage(ctx, dir, gitURL, f.branch)
	if err != nil {
		return nil, err
	}
	pi, err := patchinfo.Parse([]byte(pkg.Patchinfo.XML))
	if err != nil {
		return nil, err
	}
	if !f.dryRun {
		if err := store.UpsertPackage(ctx, project, pkg); err != nil {
			return nil, fmt.Errorf("store package: %w", err)
		}
	}
	return &patchinfoAddOutput{
		Project: project, Package: pkg.Package.Name, Tree: pkg.Patchinfo.Tree, Git: gitURL,
		Incident: pi.Incident, Category: pi.Category, Packages: nonNil(pi.Packages), DryRun: f.dryRun,
	}, nil
}

func renderPatchinfoAdd(stdout, stderr io.Writer, out *patchinfoAddOutput, opts OutputOptions) error {
	if opts.JSON {
		return writeIndentedJSON(stdout, out)
	}
	_, err := fmt.Fprintf(stderr, "added patchinfo %s (incident %s, %s, %d packages, tree %s) to %s (dry-run=%t)\n",
		out.Package, out.Incident, out.Category, len(out.Packages), out.Tree, out.Project, out.DryRun)
	return err
}

func writeIndentedJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
