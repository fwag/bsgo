package cli

import (
	"errors"

	"github.com/openSUSE/bsgo/pkg/storage"
	"github.com/spf13/cobra"
)

func newPackageBuildlogCmd(store storage.Store, opts *OutputOptions) *cobra.Command {
	var repo, arch, jobID, serverURL string
	var follow bool
	var lastLines int
	cmd := &cobra.Command{
		Use:   "buildlog <project>/<package>[:<flavor>]",
		Short: "Print the build log of a package (osc buildlog)",
		Long: `Print the build log of the current or last build of a package, like
"osc buildlog <project> <package> <repository> <arch>".

The job is the one recorded in the build state of the unit for --repo and
--arch (omit them when the unit is built in one place only). With --job the
log of that job is printed instead and the build state is not read; the
package argument is then still required but unused.

A finished job prints its stored log and the command exits. A job that is
running streams live until it ends, like "bsgo job logs -f". --last-lines N
prints only the last N lines of a stored log ("osc buildlog -l N").

With --json every line is one object {job_id, log} on stdout; errors go to
stderr. Reads the build state from the database (DATABASE_URL) and the log from
the server (--server, BSGO_SERVER_URL).`,
		Example: `  bsgo package buildlog SUSE:SLFO:1.2/7zip --repo standard --arch x86_64
  bsgo package buildlog SUSE:SLFO:1.2/python-base:python313 --repo standard --arch x86_64 --last-lines 50
  bsgo package buildlog SUSE:SLFO:1.2/7zip --repo standard --arch x86_64 --follow
  bsgo package buildlog SUSE:SLFO:1.2/7zip --job 32acad94-92b0-5e73-93f4-bfa59c3454ba --json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ref, err := parsePackageRef(args[0])
			if err != nil {
				return err
			}
			if lastLines < 0 {
				return errors.New("--last-lines must not be negative")
			}
			running := false
			if jobID == "" {
				st, err := resolveUnitState(cmd.Context(), store, ref, repo, arch)
				if err != nil {
					return err
				}
				if jobID, err = unitJobID(st, ref); err != nil {
					return err
				}
				running = jobRunning(st.State)
			}
			// A running job has no stored log, so it can only be followed.
			stream := follow || (running && lastLines == 0)
			return streamJobLogs(cmd.Context(), resolveServerURL(serverURL), jobID, stream, lastLines, opts, cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "Repository (build target) of the unit; optional when it is built in one place")
	cmd.Flags().StringVar(&arch, "arch", "", "Architecture of the unit; optional when it is built in one place")
	cmd.Flags().StringVar(&jobID, "job", "", "Print the log of this job instead of the unit's current or last job")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "Stream the log of a running job live until the job ends")
	cmd.Flags().IntVarP(&lastLines, "last-lines", "l", 0, "Print only the last N lines of the stored log")
	addServerFlag(cmd, &serverURL)
	return cmd
}
