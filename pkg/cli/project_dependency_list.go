package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/openSUSE/bsgo/pkg/storage"
	"github.com/spf13/cobra"
)

const dependencyListLong = `List the dependencies of one target of a stored project, in path order.

Each entry shows its key (the value to pass to "bsgo project dependency set --name"), its
kind (url or project), the url or project/target it points to, and the architectures it is
restricted to. An empty archs list means every architecture of the target.

With --json, stdout carries {"project","target","architectures","dependencies":[{"key","kind",
"url","project","target","type","archs"}]}; arrays are never null.`

const dependencyListExample = `  bsgo project dependency list SUSE:SLFO:1.2 --target standard
  bsgo project dependency list SUSE:SLFO:1.2 --target standard --json`

type dependencyListEntry struct {
	Key     string   `json:"key"`
	Kind    string   `json:"kind"`
	URL     string   `json:"url"`
	Project string   `json:"project"`
	Target  string   `json:"target"`
	Type    string   `json:"type"`
	Archs   []string `json:"archs"`
}

type dependencyListOutput struct {
	Project       string                `json:"project"`
	Target        string                `json:"target"`
	Architectures []string              `json:"architectures"`
	Dependencies  []dependencyListEntry `json:"dependencies"`
}

func newProjectDependencyListCmd(store storage.Store, opts *OutputOptions) *cobra.Command {
	var target string
	cmd := &cobra.Command{
		Use:     "list <project> --target <target>",
		Short:   "List the dependencies of a project target",
		Long:    dependencyListLong,
		Example: dependencyListExample,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			out, err := listDependencies(ctx, store, args[0], target)
			if err != nil {
				return err
			}
			if opts.JSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(out)
			}
			for _, d := range out.Dependencies {
				archs := "all"
				if len(d.Archs) > 0 {
					archs = strings.Join(d.Archs, ",")
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\n", d.Key, d.Kind, archs)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&target, "target", "", "target (repository) of the project (required)")
	_ = cmd.MarkFlagRequired("target")
	return cmd
}

func listDependencies(ctx context.Context, store storage.Store, project, target string) (*dependencyListOutput, error) {
	prj, err := store.GetProject(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("project %q not found: %w", project, err)
	}
	t, ok := prj.Targets[target]
	if !ok {
		return nil, fmt.Errorf("project %s has no target %q", project, target)
	}
	out := &dependencyListOutput{Project: project, Target: target, Architectures: nonNil(t.Architectures), Dependencies: []dependencyListEntry{}}
	for _, d := range t.Dependencies {
		kind := "project"
		if d.URL != "" {
			kind = "url"
		}
		out.Dependencies = append(out.Dependencies, dependencyListEntry{
			Key: d.Key(), Kind: kind, URL: d.URL, Project: d.Project, Target: d.Target, Type: d.Type, Archs: nonNil(d.Archs),
		})
	}
	return out, nil
}
