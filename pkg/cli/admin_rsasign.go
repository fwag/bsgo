package cli

import (
	"fmt"
	"strings"

	"github.com/openSUSE/bsgo/pkg/signing"
	"github.com/spf13/cobra"
)

func newAdminRSASignAllowCmd(opts *OutputOptions) *cobra.Command {
	var rules []string
	cmd := &cobra.Command{
		Use:   "rsasign-allow [<project> <package>]",
		Short: "Show which packages may obtain rsasign signatures of the project key",
		Long: `Show the rsasign allow-list: the units whose builds may ask bsgo-server to sign their
*.cpio.rsasign archives (kernels, kernel module packages, bootloaders) for the
follow-up build. It is operator configuration of bsgo-server, not project data:
rules "<project pattern>=<package glob>[,<package glob>...]" given by
'bsgo-server --rsasign-allow' (repeatable) or BSGO_RSASIGN_ALLOW (separated by ";");
a rule replaces the built-in rule of the same project pattern, an empty rule disables
the pattern. The built-in rule is SUSE:SLFO:1.2=kernel-*,*-kmp-*,grub2,shim,fwupd-efi.
Package globs match the source package name and the full unit name (package:flavor).

The list is computed locally from the built-in rules, BSGO_RSASIGN_ALLOW of this
process and --rsasign-allow: run it with the environment of bsgo-server (for example
the unit's EnvironmentFile) to see what the server enforces. With a project and a
package it reports whether that unit is allowed (exit status 0 either way).

Output: with --json {"entries": [{"project", "packages", "source"}...]} or, when a
unit is given, {"project", "package", "allowed"}; "source" is "default" for built-in
rules and "config" for configured ones.

Examples:
  bsgo admin rsasign-allow
  BSGO_RSASIGN_ALLOW='home:*=mykernel*' bsgo admin rsasign-allow --json
  bsgo admin rsasign-allow SUSE:SLFO:1.2 kernel-source:kernel-default`,
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 0 && len(args) != 2 {
				return fmt.Errorf("want no arguments or a project and a package, got %d", len(args))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			al, err := signing.ParseAllowListEnv(rules...)
			if err != nil {
				return err
			}
			if len(args) == 2 {
				return renderAllowCheck(cmd, al, args[0], args[1], *opts)
			}
			return renderAllowEntries(cmd, al, *opts)
		},
	}
	cmd.Flags().StringArrayVar(&rules, "rsasign-allow", nil, "Allow rule <project pattern>=<package glob>[,<package glob>...] (repeatable), as for bsgo-server")
	return cmd
}

func renderAllowCheck(cmd *cobra.Command, al *signing.AllowList, project, pkg string, opts OutputOptions) error {
	allowed := al.Allowed(project, pkg)
	verdict := "not allowed"
	if allowed {
		verdict = "allowed"
	}
	result := map[string]any{"project": project, "package": pkg, "allowed": allowed}
	return Render(cmd.OutOrStdout(), fmt.Sprintf("%s %s: %s", project, pkg, verdict), result, verdict, opts)
}

func renderAllowEntries(cmd *cobra.Command, al *signing.AllowList, opts OutputOptions) error {
	entries := al.Entries()
	var sb strings.Builder
	if len(entries) == 0 {
		sb.WriteString("No rsasign allow rules: no unit may obtain rsasign signatures.")
	}
	for _, e := range entries {
		fmt.Fprintf(&sb, "%s = %s (%s)\n", e.Project, strings.Join(e.Packages, ","), e.Source)
	}
	result := map[string]any{"entries": entries}
	return Render(cmd.OutOrStdout(), strings.TrimRight(sb.String(), "\n"), result, "", opts)
}
