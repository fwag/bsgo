package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/cli"
	"github.com/openSUSE/bsgo/pkg/storage"
)

func TestCLIJobLogsStreaming(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/jobs/job-cli-01/logs" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: [12:00:00] starting build\n\ndata: [12:00:01] compilation complete\n\ndata: build SUCCEEDED\n\n")
	}))
	defer ts.Close()

	store := storage.NewMemoryStore()
	cmd := cli.NewRootCommand(store)
	outBuf := new(bytes.Buffer)
	cmd.SetOut(outBuf)

	cmd.SetArgs([]string{"job", "logs", "job-cli-01", "--server", ts.URL})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("failed executing job logs: %v", err)
	}

	output := outBuf.String()
	if !strings.Contains(output, "starting build") {
		t.Errorf("expected 'starting build' in output, got: %s", output)
	}
	if !strings.Contains(output, "compilation complete") {
		t.Errorf("expected 'compilation complete' in output, got: %s", output)
	}
}

func TestCLIJobLogsJSON(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: step 1\n\ndata: build SUCCEEDED\n\n")
	}))
	defer ts.Close()

	store := storage.NewMemoryStore()
	cmd := cli.NewRootCommand(store)
	outBuf := new(bytes.Buffer)
	cmd.SetOut(outBuf)

	cmd.SetArgs([]string{"job", "logs", "job-json-01", "--server", ts.URL, "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("failed executing job logs: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
	if len(lines) == 0 {
		t.Fatalf("expected JSON output lines, got empty")
	}

	var parsed map[string]string
	if err := json.Unmarshal([]byte(lines[0]), &parsed); err != nil {
		t.Fatalf("failed unmarshalling JSON line %q: %v", lines[0], err)
	}

	if parsed["job_id"] != "job-json-01" {
		t.Errorf("expected job_id job-json-01, got %s", parsed["job_id"])
	}
	if parsed["log"] != "step 1" {
		t.Errorf("expected log 'step 1', got %s", parsed["log"])
	}
}

// A finished job: the server sends the stored log and closes the stream with
// no terminal marker line. The command must print it and return.
func TestCLIJobLogsFinishedJobReturns(t *testing.T) {
	var gotQuery string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: one\n\ndata: two\n\ndata: three\n\n")
	}))
	defer ts.Close()

	tests := []struct {
		name      string
		args      []string
		wantOut   string
		wantQuery string
	}{
		{name: "whole log", args: []string{"--server", ts.URL}, wantOut: "one\ntwo\nthree\n"},
		{name: "follow asks the server to stream", args: []string{"--server", ts.URL, "-f"}, wantOut: "one\ntwo\nthree\n", wantQuery: "follow=1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd := cli.NewRootCommand(storage.NewMemoryStore())
			out := new(bytes.Buffer)
			cmd.SetOut(out)
			cmd.SetArgs(append([]string{"job", "logs", "job-done"}, tc.args...))
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if out.String() != tc.wantOut {
				t.Errorf("out %q, want %q", out.String(), tc.wantOut)
			}
			if gotQuery != tc.wantQuery {
				t.Errorf("query %q, want %q", gotQuery, tc.wantQuery)
			}
		})
	}
}

func TestCLIJobLogsNotArchived(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no stored log for job x: it is still running", http.StatusNotFound)
	}))
	defer ts.Close()
	cmd := cli.NewRootCommand(storage.NewMemoryStore())
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(new(bytes.Buffer))
	cmd.SetArgs([]string{"job", "logs", "x", "--server", ts.URL})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "no stored log") {
		t.Fatalf("err = %v", err)
	}
}
