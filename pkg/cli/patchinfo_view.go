package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/openSUSE/bsgo/pkg/manifest"
	"github.com/openSUSE/bsgo/pkg/patchinfo"
	"github.com/openSUSE/bsgo/pkg/scheduler/buildrepo"
	"github.com/openSUSE/bsgo/pkg/storage"
	"github.com/openSUSE/bsgo/pkg/storage/s3"
	"github.com/spf13/cobra"
)

// ObjectReader reads objects of the artifact store.
type ObjectReader interface {
	GetObject(ctx context.Context, key string) ([]byte, error)
}

// ObjectReaderOpener connects the artifact store; the returned close function
// may be nil.
type ObjectReaderOpener func(ctx context.Context) (ObjectReader, func(), error)

type patchinfoState struct {
	Repo    string `json:"repo"`
	Arch    string `json:"arch"`
	State   string `json:"state"`
	Details string `json:"details,omitempty"`
}

type patchinfoEntry struct {
	Name     string           `json:"name"`
	Incident string           `json:"incident"`
	Category string           `json:"category"`
	Rating   string           `json:"rating"`
	Summary  string           `json:"summary"`
	Packages []string         `json:"packages"`
	Tree     string           `json:"tree"`
	Error    string           `json:"error,omitempty"`
	States   []patchinfoState `json:"states"`
}

// patchinfoEntries lists the patchinfo packages of the project with their
// states, filtered by repo, arch and state ("" matches all).
func patchinfoEntries(ctx context.Context, store storage.Store, project, repo, arch, state string) ([]patchinfoEntry, error) {
	pkgs, err := store.ListPackages(ctx, project)
	if err != nil {
		return nil, err
	}
	rows, err := store.ListBuildStates(ctx, project, storage.BuildStateFilter{Repo: repo, Arch: arch})
	if err != nil {
		return nil, err
	}
	byPkg := map[string][]patchinfoState{}
	for _, r := range rows {
		if state == "" || r.State == state {
			byPkg[r.Package] = append(byPkg[r.Package], patchinfoState{Repo: r.Repo, Arch: r.Arch, State: r.State, Details: r.Details})
		}
	}
	out := []patchinfoEntry{}
	for _, p := range pkgs {
		if p.Patchinfo == nil {
			continue
		}
		e := newPatchinfoEntry(p)
		e.States = byPkg[p.Package.Name]
		if e.States == nil {
			e.States = []patchinfoState{}
		}
		if state != "" && len(e.States) == 0 {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

func newPatchinfoEntry(p *manifest.PackageManifest) patchinfoEntry {
	e := patchinfoEntry{Name: p.Package.Name, Tree: p.Patchinfo.Tree, Packages: []string{}}
	pi, err := patchinfo.Parse([]byte(p.Patchinfo.XML))
	if err != nil {
		e.Error = err.Error()
		return e
	}
	e.Incident, e.Category, e.Rating, e.Summary = pi.Incident, pi.Category, pi.Rating, pi.Summary
	e.Packages = nonNil(pi.Packages)
	return e
}

func newPatchinfoListCmd(store storage.Store, opts *OutputOptions) *cobra.Command {
	var repo, arch, state string
	cmd := &cobra.Command{
		Use:   "list <project> [--repo <repo>] [--arch <arch>] [--state <state>]",
		Short: "List the patchinfos of a project with their build states",
		Long: `List the patchinfo packages of a project: incident, category, rating, summary, the
listed packages and the build state per repository and architecture. The filters
narrow the states shown; with --state only patchinfos that have such a state are listed.
With --json, stdout carries one JSON array (never null) ordered by name.`,
		Example: `  bsgo patchinfo list SUSE:SLFO:1.2
  bsgo patchinfo list SUSE:SLFO:1.2 --repo standard --arch x86_64 --state blocked --json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			list, err := patchinfoEntries(ctx, store, args[0], repo, arch, state)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeIndentedJSON(cmd.OutOrStdout(), list)
			}
			return writePatchinfoList(cmd.OutOrStdout(), list)
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&repo, "repo", "", "only this repository")
	fl.StringVar(&arch, "arch", "", "only this architecture")
	fl.StringVar(&state, "state", "", "only this build state, for example succeeded, blocked, broken, excluded")
	return cmd
}

func writePatchinfoList(w io.Writer, list []patchinfoEntry) error {
	for _, e := range list {
		var states []string
		for _, s := range e.States {
			states = append(states, s.Repo+"/"+s.Arch+"="+s.State)
		}
		if _, err := fmt.Fprintf(w, "%s\tincident=%s\t%s\t%s\t%s\n", e.Name, e.Incident, e.Category, e.Rating, strings.Join(states, ",")); err != nil {
			return err
		}
	}
	return nil
}

type patchinfoIssue struct {
	Tracker string `json:"tracker"`
	ID      string `json:"id"`
	Title   string `json:"title"`
}

type patchinfoShowOutput struct {
	patchinfoEntry
	Description string           `json:"description"`
	Issues      []patchinfoIssue `json:"issues"`
	// UpdateinfoXML is the updateinfo.xml of the build, "" when the patchinfo
	// has not succeeded in the selected repository and architecture.
	UpdateinfoXML string `json:"updateinfo_xml"`
}

func newPatchinfoShowCmd(store storage.Store, opts *OutputOptions, open ObjectReaderOpener) *cobra.Command {
	var repo, arch string
	cmd := &cobra.Command{
		Use:   "show <project> <name> [--repo <repo>] [--arch <arch>] [--json]",
		Short: "Show a patchinfo and the updateinfo its build rendered",
		Long: `Show the parsed patchinfo of a project package, its build states and, when it
succeeded, the updateinfo.xml its build wrote to the artifact store (the entry the
publisher merges into repodata). Needs the artifact store (S3_ENDPOINT, S3_BUCKET and
credentials as the server) only for that last part. Several succeeded repositories
or architectures need --repo and --arch to select one.`,
		Example: `  bsgo patchinfo show SUSE:SLFO:1.2 patchinfo.20251006123844251143.90520734224245 --arch x86_64
  bsgo patchinfo show SUSE:SLFO:1.2 patchinfo.20251006123844251143.90520734224245 --repo standard --arch x86_64 --json`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			out, err := showPatchinfo(ctx, store, open, args[0], args[1], repo, arch)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeIndentedJSON(cmd.OutOrStdout(), out)
			}
			return writePatchinfoShow(cmd.OutOrStdout(), out)
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "only this repository")
	cmd.Flags().StringVar(&arch, "arch", "", "only this architecture")
	return cmd
}

func showPatchinfo(ctx context.Context, store storage.Store, open ObjectReaderOpener, project, name, repo, arch string) (*patchinfoShowOutput, error) {
	pkg, err := store.GetPackage(ctx, project, name)
	if err != nil {
		return nil, fmt.Errorf("package %s/%s: %w", project, name, err)
	}
	if pkg.Patchinfo == nil {
		return nil, fmt.Errorf("%s/%s is not a patchinfo", project, name)
	}
	list, err := patchinfoEntries(ctx, store, project, repo, arch, "")
	if err != nil {
		return nil, err
	}
	out := &patchinfoShowOutput{patchinfoEntry: newPatchinfoEntry(pkg), Issues: []patchinfoIssue{}}
	out.States = []patchinfoState{}
	for _, e := range list {
		if e.Name == name {
			out.States = e.States
		}
	}
	if pi, err := patchinfo.Parse([]byte(pkg.Patchinfo.XML)); err == nil {
		out.Description = pi.Description
		for _, is := range pi.Issues {
			out.Issues = append(out.Issues, patchinfoIssue{Tracker: is.Tracker, ID: is.ID, Title: is.Title})
		}
	}
	out.UpdateinfoXML, err = readUpdateinfo(ctx, open, project, name, out.States)
	return out, err
}

// readUpdateinfo reads the updateinfo.xml of the one succeeded state, or ""
// when there is none.
func readUpdateinfo(ctx context.Context, open ObjectReaderOpener, project, name string, states []patchinfoState) (string, error) {
	var ok []patchinfoState
	for _, s := range states {
		if s.State == storage.StateSucceeded {
			ok = append(ok, s)
		}
	}
	switch {
	case len(ok) == 0:
		return "", nil
	case len(ok) > 1:
		return "", errors.New("several repositories or architectures succeeded: select one with --repo and --arch")
	case open == nil:
		return "", errors.New("no artifact store configured")
	}
	rd, closeFn, err := open(ctx)
	if err != nil {
		return "", fmt.Errorf("connecting the artifact store: %w", err)
	}
	if closeFn != nil {
		defer closeFn()
	}
	prefix := buildrepo.ArtifactPrefix(buildrepo.Prpa{Project: project, Repo: ok[0].Repo, Arch: ok[0].Arch}, name)
	data, err := rd.GetObject(ctx, prefix+"updateinfo.xml")
	if err != nil {
		return "", fmt.Errorf("reading %supdateinfo.xml: %w", prefix, err)
	}
	return string(data), nil
}

func writePatchinfoShow(w io.Writer, o *patchinfoShowOutput) error {
	if _, err := fmt.Fprintf(w, "name: %s\nincident: %s\ncategory: %s\nrating: %s\nsummary: %s\ntree: %s\npackages: %s\n",
		o.Name, o.Incident, o.Category, o.Rating, o.Summary, o.Tree, strings.Join(o.Packages, " ")); err != nil {
		return err
	}
	if o.Error != "" {
		if _, err := fmt.Fprintf(w, "error: %s\n", o.Error); err != nil {
			return err
		}
	}
	for _, s := range o.States {
		if _, err := fmt.Fprintf(w, "state %s/%s: %s %s\n", s.Repo, s.Arch, s.State, s.Details); err != nil {
			return err
		}
	}
	if o.UpdateinfoXML != "" {
		_, err := fmt.Fprintf(w, "\n%s", o.UpdateinfoXML)
		return err
	}
	return nil
}

// openObjectReaderFromEnv connects to S3 (S3_ENDPOINT, S3_BUCKET and
// credentials as the server).
func openObjectReaderFromEnv(ctx context.Context) (ObjectReader, func(), error) {
	st, err := s3.NewS3Storage(ctx, envOr("S3_ENDPOINT", "http://localhost:3900"), "garage", envOr("S3_BUCKET", "bsgo-artifacts"), "", "")
	if err != nil {
		return nil, nil, err
	}
	return s3.Blobs{Store: st}, nil, nil
}
