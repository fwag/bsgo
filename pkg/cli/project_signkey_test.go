package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/cli"
	"github.com/openSUSE/bsgo/pkg/storage"
)

const testPEM = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"

type fakeCerts struct {
	err     error
	project string
	flavor  string
}

func (f *fakeCerts) SSLCert(_ context.Context, project, flavor string) ([]byte, string, error) {
	f.project, f.flavor = project, flavor
	if f.err != nil {
		return nil, "", f.err
	}
	return []byte(testPEM), "ABCD1234", nil
}

func runSSLCert(t *testing.T, certs *fakeCerts, openErr error, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	open := func(context.Context, storage.Store) (cli.SSLCertSource, error) {
		if openErr != nil {
			return nil, openErr
		}
		return certs, nil
	}
	root := cli.NewRootCommand(storage.NewMemoryStore(), cli.WithSignerOpener(open))
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(append([]string{"project", "signkey", "sslcert"}, args...))
	err = root.Execute()
	return out.String(), errOut.String(), err
}

func TestProjectSignkeySSLCert(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		certs      fakeCerts
		openErr    error
		wantErr    string
		wantFlavor string
		check      func(t *testing.T, stdout string)
	}{
		{name: "human output", args: []string{"SUSE:SLFO:1.2"}, wantFlavor: "default",
			check: func(t *testing.T, out string) {
				for _, want := range []string{"SUSE:SLFO:1.2", "ABCD1234", "-----BEGIN CERTIFICATE-----"} {
					if !strings.Contains(out, want) {
						t.Errorf("output lacks %q:\n%s", want, out)
					}
				}
			}},
		{name: "json is a single object without decoration", args: []string{"p", "--json"}, wantFlavor: "default",
			check: func(t *testing.T, out string) {
				var got map[string]string
				if err := json.Unmarshal([]byte(out), &got); err != nil {
					t.Fatalf("stdout is not one JSON object: %v\n%s", err, out)
				}
				if got["project"] != "p" || got["fingerprint"] != "ABCD1234" || got["certificate"] != testPEM || got["flavor"] != "default" {
					t.Errorf("json = %v", got)
				}
				if strings.Contains(out, "\x1b[") {
					t.Error("ANSI escapes in --json output")
				}
			}},
		{name: "quiet prints the PEM only", args: []string{"p", "--quiet"}, wantFlavor: "default",
			check: func(t *testing.T, out string) {
				if strings.TrimSpace(out) != strings.TrimSpace(testPEM) {
					t.Errorf("output = %q", out)
				}
			}},
		{name: "flavor is passed on", args: []string{"p", "--flavor", "appx"}, wantFlavor: "appx"},
		{name: "project without key", args: []string{"p"}, certs: fakeCerts{err: errors.New("no signing key")}, wantErr: "no signing key"},
		{name: "signd unreachable", args: []string{"p"}, openErr: errors.New("dial refused"), wantErr: "dial refused"},
		{name: "project is required", args: nil, wantErr: "accepts 1 arg"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			certs := tc.certs
			out, errOut, err := runSSLCert(t, &certs, tc.openErr, tc.args...)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				if out != "" {
					t.Errorf("stdout not empty on error: %q", out)
				}
				return
			}
			if err != nil {
				t.Fatalf("%v (stderr %s)", err, errOut)
			}
			if certs.flavor != tc.wantFlavor {
				t.Errorf("flavor = %q, want %q", certs.flavor, tc.wantFlavor)
			}
			if tc.check != nil {
				tc.check(t, out)
			}
		})
	}
}
