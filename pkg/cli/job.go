package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/spf13/cobra"
)

func newJobCmd(opts *OutputOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "job",
		Short: "Manage and inspect asynchronous build jobs",
	}

	cmd.AddCommand(newJobLogsCmd(opts))
	return cmd
}

func newJobLogsCmd(opts *OutputOptions) *cobra.Command {
	var follow bool
	var serverURL string

	cmd := &cobra.Command{
		Use:   "logs <job-id>",
		Short: "Print the build log of a job",
		Long: `Print the build log of a job.

A finished job returns its stored log and the command exits. A running job has
no stored log yet: use --follow to stream it live until the job ends.

With --json every log line is one object {job_id, log} on stdout.`,
		Example: `  bsgo job logs 32acad94-92b0-5e73-93f4-bfa59c3454ba
  bsgo job logs 32acad94-92b0-5e73-93f4-bfa59c3454ba --follow
  bsgo job logs 32acad94-92b0-5e73-93f4-bfa59c3454ba --json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return streamJobLogs(cmd.Context(), resolveServerURL(serverURL), args[0], follow, 0, opts, cmd.OutOrStdout())
		},
	}

	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "Stream the log of a running job live until the job ends")
	addServerFlag(cmd, &serverURL)
	return cmd
}

func addServerFlag(cmd *cobra.Command, serverURL *string) {
	cmd.Flags().StringVar(serverURL, "server", "", "BSGO server URL (defaults to BSGO_SERVER_URL or http://localhost:8080)")
}

func resolveServerURL(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	return envOr("BSGO_SERVER_URL", "http://localhost:8080")
}

// streamJobLogs prints the log of a job from the server. Without follow it
// reads the stored log to its end; with follow it keeps the stream open until
// the job ends. lastLines > 0 prints only the last lines (not with follow).
func streamJobLogs(ctx context.Context, serverURL, jobID string, follow bool, lastLines int, opts *OutputOptions, out io.Writer) error {
	if follow && lastLines > 0 {
		return fmt.Errorf("--last-lines cannot be combined with --follow")
	}
	reqURL := fmt.Sprintf("%s/api/v1/jobs/%s/logs", strings.TrimSuffix(serverURL, "/"), url.PathEscape(jobID))
	if follow {
		reqURL += "?follow=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")

	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return fmt.Errorf("failed connecting to log server: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("%s", strings.TrimSpace(string(msg)))
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("log server returned status %d", resp.StatusCode)
	}

	lines, err := readLogLines(resp.Body, follow, func(line string) error { return printLogLine(out, jobID, line, opts) }, lastLines)
	if err != nil {
		return err
	}
	for _, l := range lines {
		if err := printLogLine(out, jobID, l, opts); err != nil {
			return err
		}
	}
	return nil
}

// readLogLines reads the data lines of an event stream. With lastLines > 0 it
// returns the last lines for the caller to print; otherwise it calls emit for
// each line at once and returns nil. With follow it stops at the terminal
// line of the build.
func readLogLines(body io.Reader, follow bool, emit func(string) error, lastLines int) ([]string, error) {
	var tail []string
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		raw, ok := strings.CutPrefix(scanner.Text(), "data: ")
		if !ok {
			continue
		}
		if lastLines > 0 {
			tail = append(tail, raw)
			if len(tail) > lastLines {
				tail = tail[1:]
			}
		} else if err := emit(raw); err != nil {
			return nil, err
		}
		if follow && isTerminalLogLine(raw) {
			break
		}
	}
	return tail, scanner.Err()
}

func isTerminalLogLine(line string) bool {
	return strings.Contains(line, "build SUCCEEDED") || strings.Contains(line, "build FAILED") || strings.Contains(line, "build ABORTED")
}

func printLogLine(out io.Writer, jobID, line string, opts *OutputOptions) error {
	if !opts.JSON {
		_, err := fmt.Fprintln(out, line)
		return err
	}
	data, err := json.Marshal(map[string]string{"job_id": jobID, "log": line})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, string(data))
	return err
}
