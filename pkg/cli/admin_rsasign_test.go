package cli_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/cli"
	"github.com/openSUSE/bsgo/pkg/storage"
)

func runAllow(t *testing.T, env string, args ...string) (string, error) {
	t.Helper()
	t.Setenv("BSGO_RSASIGN_ALLOW", env)
	root := cli.NewRootCommand(storage.NewMemoryStore())
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&bytes.Buffer{})
	root.SetArgs(append([]string{"admin", "rsasign-allow"}, args...))
	err := root.Execute()
	return out.String(), err
}

func TestAdminRSASignAllowEntries(t *testing.T) {
	type entry struct {
		Project  string   `json:"project"`
		Packages []string `json:"packages"`
		Source   string   `json:"source"`
	}
	tests := []struct {
		name string
		env  string
		args []string
		want []entry
	}{
		{"built-in", "", nil, []entry{{"SUSE:SLFO:1.2", []string{"kernel-*", "*-kmp-*", "grub2", "shim", "fwupd-efi"}, "default"}}},
		{"env rule", "home:*=k*", nil, []entry{
			{"SUSE:SLFO:1.2", []string{"kernel-*", "*-kmp-*", "grub2", "shim", "fwupd-efi"}, "default"},
			{"home:*", []string{"k*"}, "config"}}},
		{"flag replaces the built-in", "", []string{"--rsasign-allow", "SUSE:SLFO:1.2=only"}, []entry{{"SUSE:SLFO:1.2", []string{"only"}, "config"}}},
		{"empty rule disables", "", []string{"--rsasign-allow", "SUSE:SLFO:1.2="}, []entry{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runAllow(t, tc.env, append([]string{"--json"}, tc.args...)...)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Entries []entry `json:"entries"`
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatalf("not JSON: %v\n%s", err, out)
			}
			if len(got.Entries) != len(tc.want) {
				t.Fatalf("entries %+v, want %+v", got.Entries, tc.want)
			}
			for i, w := range tc.want {
				g := got.Entries[i]
				if g.Project != w.Project || strings.Join(g.Packages, ",") != strings.Join(w.Packages, ",") || g.Source != w.Source {
					t.Errorf("entry %d = %+v, want %+v", i, g, w)
				}
			}
		})
	}
}

func TestAdminRSASignAllowCheck(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		wantAllowed bool
		wantErr     bool
	}{
		{"kernel unit", []string{"SUSE:SLFO:1.2", "kernel-source:kernel-default"}, true, false},
		{"kernel package", []string{"SUSE:SLFO:1.2", "kernel-default"}, true, false},
		{"other package", []string{"SUSE:SLFO:1.2", "systemd"}, false, false},
		{"other project", []string{"home:x", "kernel-default"}, false, false},
		{"one argument", []string{"SUSE:SLFO:1.2"}, false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runAllow(t, "", append([]string{"--json"}, tc.args...)...)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Allowed bool `json:"allowed"`
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatal(err)
			}
			if got.Allowed != tc.wantAllowed {
				t.Errorf("allowed = %v, want %v (%s)", got.Allowed, tc.wantAllowed, out)
			}
		})
	}
}

func TestAdminRSASignAllowHumanOutput(t *testing.T) {
	out, err := runAllow(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "SUSE:SLFO:1.2 = kernel-*") || !strings.Contains(out, "(default)") {
		t.Errorf("output:\n%s", out)
	}
	out, err = runAllow(t, "", "--rsasign-allow", "SUSE:SLFO:1.2=")
	if err != nil || !strings.Contains(out, "No rsasign allow rules") {
		t.Errorf("empty list output %q, %v", out, err)
	}
}
