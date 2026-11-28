package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/openSUSE/bsgo/pkg/storage"
	"github.com/spf13/cobra"
)

var (
	rebuildPolicies = []string{"transitive", "direct", "local"}
	blockPolicies   = []string{"all", "local", "never"}
)

func newProjectTargetCmd(store storage.Store, opts *OutputOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "target",
		Short: "Manage the settings of a project target",
	}
	cmd.AddCommand(newProjectTargetSetCmd(store, opts))
	return cmd
}

const targetSetLong = `Set the rebuild and block policy of one target of a stored project.

--rebuild decides when a unit is built again, like the rebuild attribute of an
OBS repository:
  transitive  (default) a build is repeated when any package in its dependency
              closure changed; failed units are retried when their meta changes
  direct      only the packages named in the recipe count
  local       only a change of the source of the unit itself rebuilds it. A unit
              with a build of its current source is done, even when its
              dependencies were rebuilt; a failed build is not retried until
              the source changes or a rebuild is forced
              ("bsgo package trigger"). Builds still record their full meta,
              so switching back to transitive rebuilds exactly the stale units.

--block decides which not-ready dependencies hold a unit back: all (default),
local (same as never here) or never.

The scheduler reads the project when it next resyncs it; wait for that or
restart the server. A bulk re-pin of sources is best done while transitive,
because local does not rebuild consumers of the changed packages.

At least one of --rebuild and --block is required. The command mutates the
stored project, so it needs --yes unless --dry-run is given. It fails when the
project or target does not exist.
With --json, stdout carries {"project","target","rebuild","block",
"previous_rebuild","previous_block","changed","dry_run"}; the policies are
the stored values and empty when the target uses the default.`

const targetSetExample = `  # Preview switching to local rebuilds
  bsgo project target set SUSE:SLFO:1.2 --target standard --rebuild local --dry-run --json

  # Apply it
  bsgo project target set SUSE:SLFO:1.2 --target standard --rebuild local --yes

  # Back to the default
  bsgo project target set SUSE:SLFO:1.2 --target standard --rebuild transitive --block all --yes`

type targetSetOutput struct {
	Project         string `json:"project"`
	Target          string `json:"target"`
	Rebuild         string `json:"rebuild"`
	Block           string `json:"block"`
	PreviousRebuild string `json:"previous_rebuild"`
	PreviousBlock   string `json:"previous_block"`
	Changed         bool   `json:"changed"`
	DryRun          bool   `json:"dry_run"`
}

func newProjectTargetSetCmd(store storage.Store, opts *OutputOptions) *cobra.Command {
	var target, rebuild, block string
	var yes, dryRun bool
	cmd := &cobra.Command{
		Use:     "set <project> --target <target> [--rebuild transitive|direct|local] [--block all|local|never] [--yes]",
		Short:   "Set the rebuild and block policy of a project target",
		Long:    targetSetLong,
		Example: targetSetExample,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if rebuild == "" && block == "" {
				return errors.New("give at least one of --rebuild and --block")
			}
			if !yes && !dryRun {
				return errors.New("refusing to modify the project without --yes (or use --dry-run)")
			}
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			out, err := setTargetPolicy(ctx, store, args[0], target, rebuild, block, dryRun)
			if err != nil {
				return err
			}
			if opts.JSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(out)
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "target %s of %s: rebuild %q block %q (changed=%t dry-run=%t)\n",
				target, args[0], out.Rebuild, out.Block, out.Changed, dryRun)
			return nil
		},
	}
	cmd.Flags().StringVar(&target, "target", "", "target (repository) of the project (required)")
	cmd.Flags().StringVar(&rebuild, "rebuild", "", "rebuild policy: transitive, direct or local")
	cmd.Flags().StringVar(&block, "block", "", "block policy: all, local or never")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "confirm the modification")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would change, store nothing")
	_ = cmd.MarkFlagRequired("target")
	return cmd
}

func setTargetPolicy(ctx context.Context, store storage.Store, project, target, rebuild, block string, dryRun bool) (*targetSetOutput, error) {
	if rebuild != "" && !slices.Contains(rebuildPolicies, rebuild) {
		return nil, fmt.Errorf("invalid --rebuild %q (want transitive, direct or local)", rebuild)
	}
	if block != "" && !slices.Contains(blockPolicies, block) {
		return nil, fmt.Errorf("invalid --block %q (want all, local or never)", block)
	}
	prj, err := store.GetProject(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("project %q not found: %w", project, err)
	}
	prj, err = cloneProject(prj)
	if err != nil {
		return nil, err
	}
	t, ok := prj.Targets[target]
	if !ok {
		return nil, fmt.Errorf("project %s has no target %q", project, target)
	}
	out := &targetSetOutput{
		Project: project, Target: target, DryRun: dryRun,
		PreviousRebuild: t.Flags.Rebuild, PreviousBlock: t.Flags.Block,
	}
	if rebuild != "" {
		t.Flags.Rebuild = rebuild
	}
	if block != "" {
		t.Flags.Block = block
	}
	out.Rebuild, out.Block = t.Flags.Rebuild, t.Flags.Block
	out.Changed = out.Rebuild != out.PreviousRebuild || out.Block != out.PreviousBlock
	if out.Changed && !dryRun {
		prj.Targets[target] = t
		if err := store.UpsertProject(ctx, prj); err != nil {
			return nil, fmt.Errorf("store project: %w", err)
		}
	}
	return out, nil
}
