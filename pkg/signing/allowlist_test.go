package signing

import (
	"reflect"
	"testing"
)

func TestDefaultAllowList(t *testing.T) {
	a := DefaultAllowList()
	tests := []struct {
		project, unit string
		want          bool
	}{
		{"SUSE:SLFO:1.2", "kernel-source", true},
		{"SUSE:SLFO:1.2", "kernel-source:kernel-default", true},
		{"SUSE:SLFO:1.2", "kernel-default-base", true},
		{"SUSE:SLFO:1.2", "nvidia-kmp-default", true},
		{"SUSE:SLFO:1.2", "nvidia-kmp", false},
		{"SUSE:SLFO:1.2", "grub2", true},
		{"SUSE:SLFO:1.2", "shim", true},
		{"SUSE:SLFO:1.2", "fwupd-efi", true},
		{"SUSE:SLFO:1.2", "systemd", false},
		{"SUSE:SLFO:1.2", "s390-tools", false},
		{"SUSE:SLFO:1.2", "grub2-extra", false},
		{"SUSE:SLFO:1.1", "kernel-source", false},
		{"home:bot", "kernel-source", false},
		{"SUSE:SLFO:1.2:Update", "kernel-source", false}, // exact project pattern
	}
	for _, tt := range tests {
		if got := a.Allowed(tt.project, tt.unit); got != tt.want {
			t.Errorf("Allowed(%q, %q) = %v, want %v", tt.project, tt.unit, got, tt.want)
		}
	}
}

func TestZeroAndNilAllowListAllowNothing(t *testing.T) {
	var zero AllowList
	var nilList *AllowList
	for _, a := range []*AllowList{&zero, nilList} {
		if a.Allowed("SUSE:SLFO:1.2", "kernel-source") {
			t.Error("empty allow-list allows a unit")
		}
		if len(a.Entries()) != 0 {
			t.Error("empty allow-list has entries")
		}
	}
}

func TestParseAllowList(t *testing.T) {
	tests := []struct {
		name  string
		rules []string
		allow map[[2]string]bool
		err   bool
	}{
		{"no rules keeps defaults", nil, map[[2]string]bool{{"SUSE:SLFO:1.2", "kernel-source"}: true}, false},
		{"rule replaces the default of its project", []string{"SUSE:SLFO:1.2=shim"}, map[[2]string]bool{
			{"SUSE:SLFO:1.2", "shim"}: true, {"SUSE:SLFO:1.2", "kernel-source"}: false}, false},
		{"empty rule disables the project", []string{"SUSE:SLFO:1.2="}, map[[2]string]bool{
			{"SUSE:SLFO:1.2", "kernel-source"}: false}, false},
		{"new project, project glob", []string{"home:bot:*=my-kernel, other"}, map[[2]string]bool{
			{"home:bot:x", "my-kernel"}: true, {"home:bot:x", "other"}: true, {"home:bot:x", "third"}: false,
			{"SUSE:SLFO:1.2", "kernel-source"}: true}, false},
		{"semicolon separated", []string{"a=x;b=y"}, map[[2]string]bool{{"a", "x"}: true, {"b", "y"}: true, {"a", "y"}: false}, false},
		{"unit pattern", []string{"p=kernel-source:kernel-kvmsmall"}, map[[2]string]bool{
			{"p", "kernel-source:kernel-kvmsmall"}: true, {"p", "kernel-source:kernel-default"}: false, {"p", "kernel-source"}: false}, false},
		{"missing equals", []string{"SUSE:SLFO:1.2"}, nil, true},
		{"empty project", []string{"=kernel-*"}, nil, true},
		{"bad package pattern", []string{"p=[x"}, nil, true},
		{"bad project pattern", []string{"[x=kernel-*"}, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, err := ParseAllowList(tt.rules...)
			if (err != nil) != tt.err {
				t.Fatalf("err = %v, want error %v", err, tt.err)
			}
			for k, want := range tt.allow {
				if got := a.Allowed(k[0], k[1]); got != want {
					t.Errorf("Allowed(%q, %q) = %v, want %v", k[0], k[1], got, want)
				}
			}
		})
	}
}

func TestAllowListEntries(t *testing.T) {
	a, err := ParseAllowList("b=y", "a=x,z")
	if err != nil {
		t.Fatal(err)
	}
	want := []AllowEntry{
		{Project: "SUSE:SLFO:1.2", Packages: defaultRules[0].Packages, Source: "default"},
		{Project: "a", Packages: []string{"x", "z"}, Source: "config"},
		{Project: "b", Packages: []string{"y"}, Source: "config"},
	}
	got := a.Entries()
	// "SUSE..." sorts before "a" and "b" (upper case first).
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Entries = %+v, want %+v", got, want)
	}
	got[1].Packages[0] = "mutated"
	if a.Entries()[1].Packages[0] != "x" {
		t.Fatal("Entries returns shared memory")
	}
}
