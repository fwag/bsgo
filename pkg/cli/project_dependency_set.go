package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/openSUSE/bsgo/pkg/manifest"
	"github.com/openSUSE/bsgo/pkg/obsimport"
	"github.com/openSUSE/bsgo/pkg/storage"
	"github.com/spf13/cobra"
)

const dependencySetLong = `Restrict a dependency of one target of a stored project to some architectures.

By default a dependency applies to every architecture of its target. With --archs the
dependency only contributes packages to the build pool of those architectures; the other
architectures resolve as if it were not in the path. This is the equivalent of an OBS
<download arch="..."> element on the repository that provides the dependency. Use
--all-archs to lift the restriction again.

--name matches the dependency key: its "name" (url entries such as the Bootstrap Dependency
"SUSE:SLFO:1.1/standard"), else its url, else "project/target". List the keys with
"bsgo project dependency list".

Scope: only the package pool and the dirty-marking of dependents are restricted. The project
configuration (prjconf) of the dependency is still layered for all architectures, as in OBS.

Effect: architectures that lose a dependency resolve their build dependencies without it, so
units that need packages only that dependency provides become unresolvable. With
"rebuild: local" units that already succeeded are kept and no rebuild job is scheduled by the
meta change; with "rebuild: transitive" or "direct" units built against its binaries are
rebuilt when the dependency is dropped from their pool. The running server picks the change
up at its next project resync or restart.

Every listed architecture must be an architecture of the target. The command mutates the stored
project, so it needs --yes unless --dry-run is given. Exactly one of --archs and --all-archs is
required. With --json, stdout carries
{"project","target","name","archs","previous_archs","changed","dry_run"}; an empty archs array
means every architecture.`

const dependencySetExample = `  # Preview: only i586 keeps resolving against SLFO 1.1
  bsgo project dependency set SUSE:SLFO:1.2 --target standard --name SUSE:SLFO:1.1/standard --archs i586 --dry-run --json

  # Apply it
  bsgo project dependency set SUSE:SLFO:1.2 --target standard --name SUSE:SLFO:1.1/standard --archs i586 --yes

  # Several architectures
  bsgo project dependency set SUSE:SLFO:1.2 --target standard --name SUSE:SLFO:1.1/standard --archs i586,x86_64 --yes

  # Roll back to every architecture
  bsgo project dependency set SUSE:SLFO:1.2 --target standard --name SUSE:SLFO:1.1/standard --all-archs --yes`

type dependencySetOutput struct {
	Project       string   `json:"project"`
	Target        string   `json:"target"`
	Name          string   `json:"name"`
	Archs         []string `json:"archs"`
	PreviousArchs []string `json:"previous_archs"`
	Changed       bool     `json:"changed"`
	DryRun        bool     `json:"dry_run"`
}

type dependencySetFlags struct {
	target, name    string
	archs           []string
	allArchs        bool
	yes, dryRun     bool
	archsFlagWasSet bool
}

func (f *dependencySetFlags) validate() error {
	switch {
	case f.archsFlagWasSet && f.allArchs:
		return errors.New("--archs and --all-archs are mutually exclusive")
	case !f.archsFlagWasSet && !f.allArchs:
		return errors.New("one of --archs or --all-archs is required")
	case f.archsFlagWasSet && len(f.archs) == 0:
		return errors.New("--archs needs at least one architecture (use --all-archs to lift the restriction)")
	case !f.yes && !f.dryRun:
		return errors.New("refusing to modify the project without --yes (or use --dry-run)")
	}
	return nil
}

func newProjectDependencySetCmd(store storage.Store, opts *OutputOptions) *cobra.Command {
	f := &dependencySetFlags{}
	cmd := &cobra.Command{
		Use:     "set <project> --target <target> --name <key> (--archs a[,b] | --all-archs) [--yes]",
		Short:   "Restrict a project target dependency to some architectures",
		Long:    dependencySetLong,
		Example: dependencySetExample,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f.archsFlagWasSet = cmd.Flags().Changed("archs")
			if err := f.validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			out, err := setDependencyArchs(ctx, store, args[0], f)
			if err != nil {
				return err
			}
			if opts.JSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(out)
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "dependency %q of %s target %s: archs [%s] (was [%s], changed=%t, dry-run=%t)\n",
				out.Name, out.Project, out.Target, strings.Join(out.Archs, ","), strings.Join(out.PreviousArchs, ","), out.Changed, out.DryRun)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.target, "target", "", "target (repository) of the project (required)")
	fl.StringVar(&f.name, "name", "", "key of the dependency: its name, else url, else project/target (required)")
	fl.StringSliceVar(&f.archs, "archs", nil, "architectures the dependency applies to, for example i586 or i586,x86_64")
	fl.BoolVar(&f.allArchs, "all-archs", false, "lift the restriction: the dependency applies to every architecture")
	fl.BoolVarP(&f.yes, "yes", "y", false, "confirm the modification")
	fl.BoolVar(&f.dryRun, "dry-run", false, "report the change, store nothing")
	_ = cmd.MarkFlagRequired("target")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

func setDependencyArchs(ctx context.Context, store storage.Store, project string, f *dependencySetFlags) (*dependencySetOutput, error) {
	prj, err := store.GetProject(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("project %q not found: %w", project, err)
	}
	prj, err = cloneProject(prj)
	if err != nil {
		return nil, err
	}
	var archs []string
	if !f.allArchs {
		archs = f.archs
	}
	previous, err := obsimport.SetDependencyArchs(prj, f.target, f.name, archs)
	if err != nil {
		return nil, err
	}
	if err := prj.ValidateDependencies(); err != nil {
		return nil, err
	}
	now := currentArchs(prj, f.target, f.name)
	out := &dependencySetOutput{
		Project: project, Target: f.target, Name: f.name, Archs: now,
		PreviousArchs: nonNil(previous), Changed: !slices.Equal(nonNil(previous), now), DryRun: f.dryRun,
	}
	if out.Changed && !f.dryRun {
		if err := store.UpsertProject(ctx, prj); err != nil {
			return nil, fmt.Errorf("store project: %w", err)
		}
	}
	return out, nil
}

func currentArchs(prj *manifest.ProjectManifest, target, key string) []string {
	for _, d := range prj.Targets[target].Dependencies {
		if d.Key() == key {
			return nonNil(d.Archs)
		}
	}
	return []string{}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
