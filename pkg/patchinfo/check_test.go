package patchinfo_test

import (
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/bininfo"
	"github.com/openSUSE/bsgo/pkg/patchinfo"
	"github.com/openSUSE/bsgo/pkg/storage"
)

func pi(t *testing.T, body string) *patchinfo.Patchinfo {
	t.Helper()
	p, err := patchinfo.Parse([]byte("<patchinfo incident=\"1\">" + body + "</patchinfo>"))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

const okBody = `<category>security</category><seperate_build_arch/>`

func TestCheck(t *testing.T) {
	ok := patchinfo.Member{State: storage.StateSucceeded, HasBinaries: true}
	tests := []struct {
		name      string
		body      string
		members   map[string]patchinfo.Member
		cands     []string
		unchanged bool
		action    string
		details   string
		listed    string
	}{
		{"build", okBody + `<package>a</package><package>b</package>`, map[string]patchinfo.Member{"a": ok, "b": ok}, nil, false, patchinfo.ActionBuild, "", "a,b"},
		{"build covers flavors", okBody + `<package>p</package><package>p:qt6</package>`, map[string]patchinfo.Member{"p": ok, "p:qt6": ok}, nil, false, patchinfo.ActionBuild, "", "p,p:qt6"},
		{"no package element takes every candidate", okBody, map[string]patchinfo.Member{"a": ok, "b": ok}, []string{"a", "b"}, false, patchinfo.ActionBuild, "", "a,b"},
		{"no packages at all", okBody, nil, nil, false, patchinfo.ActionBroken, "no packages found", ""},
		{"missing package", okBody + `<package>b</package><package>a</package>`, map[string]patchinfo.Member{}, nil, false, patchinfo.ActionBroken, "missing packages: a, b", ""},
		{"missing flavor", okBody + `<package>p:gone</package>`, map[string]patchinfo.Member{"p": ok}, nil, false, patchinfo.ActionBroken, "missing packages: p:gone", ""},
		{"broken before unchanged", okBody + `<package>x</package>`, map[string]patchinfo.Member{}, nil, true, patchinfo.ActionBroken, "missing packages: x", ""},
		{"unchanged is done even when a package is building", okBody + `<package>a</package>`,
			map[string]patchinfo.Member{"a": {State: storage.StateBuilding}}, nil, true, patchinfo.ActionDone, "", ""},
		{"building blocks", okBody + `<package>a</package>`, map[string]patchinfo.Member{"a": {State: storage.StateBuilding}}, nil, false,
			patchinfo.ActionBlocked, "a (building)", ""},
		{"failed blocks", okBody + `<package>a</package><package>b</package>`,
			map[string]patchinfo.Member{"a": ok, "b": {State: storage.StateFailed}}, nil, false, patchinfo.ActionBlocked, "b (failed)", ""},
		{"never built (blocked) blocks", okBody + `<package>a</package>`, map[string]patchinfo.Member{"a": {State: storage.StateBlocked}}, nil, false,
			patchinfo.ActionBlocked, "a (blocked)", ""},
		{"excluded is skipped", okBody + `<package>a</package><package>b</package>`,
			map[string]patchinfo.Member{"a": ok, "b": {State: storage.StateExcluded}}, nil, false, patchinfo.ActionBuild, "", "a"},
		{"all excluded", okBody + `<package>a</package><package>b</package>`,
			map[string]patchinfo.Member{"a": {State: storage.StateExcluded}, "b": {State: storage.StateExcluded}}, nil, false,
			patchinfo.ActionExcluded, "no package enabled", ""},
		{"disabled without binaries is skipped", okBody + `<package>a</package><package>b</package>`,
			map[string]patchinfo.Member{"a": ok, "b": {State: storage.StateDisabled}}, nil, false, patchinfo.ActionBuild, "", "a"},
		{"disabled with binaries is copied", okBody + `<package>a</package><package>b</package>`,
			map[string]patchinfo.Member{"a": ok, "b": {State: storage.StateDisabled, HasBinaries: true}}, nil, false, patchinfo.ActionBuild, "", "a,b"},
		{"only disabled is not enabled", okBody + `<package>b</package>`,
			map[string]patchinfo.Member{"b": {State: storage.StateDisabled, HasBinaries: true}}, nil, false, patchinfo.ActionExcluded, "no package enabled", ""},
		{"no binaries", okBody + `<package>a</package>`, map[string]patchinfo.Member{"a": {State: storage.StateSucceeded}}, nil, false,
			patchinfo.ActionBroken, "no binaries found", ""},
		{"stopped", okBody + `<stopped>wait</stopped><package>a</package>`, map[string]patchinfo.Member{"a": ok}, nil, false,
			patchinfo.ActionBroken, "patchinfo is stopped: wait", ""},
		{"no category", `<seperate_build_arch/><package>a</package>`, map[string]patchinfo.Member{"a": ok}, nil, false,
			patchinfo.ActionBroken, "patchinfo lacks category", ""},
		{"ptf", `<category>ptf</category><seperate_build_arch/><package>a</package>`, map[string]patchinfo.Member{"a": ok}, nil, false,
			patchinfo.ActionBroken, "patchinfo category ptf is not supported (plan 08)", ""},
		{"not separate", `<category>security</category><package>a</package>`, map[string]patchinfo.Member{"a": ok}, nil, false,
			patchinfo.ActionBroken, "patchinfo without seperate_build_arch is not supported (plan 08)", ""},
		{"releasetarget", okBody + `<releasetarget project="a:b"/><package>a</package>`, map[string]patchinfo.Member{"a": ok}, nil, false,
			patchinfo.ActionBroken, "patchinfo releasetarget is not supported (plan 08)", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v := patchinfo.Check(patchinfo.CheckInput{Patchinfo: pi(t, tc.body), Members: tc.members, Candidates: tc.cands, Unchanged: tc.unchanged})
			if v.Action != tc.action || v.Details != tc.details || strings.Join(v.Listed, ",") != tc.listed {
				t.Errorf("got %s %q %v, want %s %q %q", v.Action, v.Details, v.Listed, tc.action, tc.details, tc.listed)
			}
		})
	}
}

func TestCheckBlockedTextLimitsToTen(t *testing.T) {
	members := map[string]patchinfo.Member{}
	var body strings.Builder
	body.WriteString(okBody)
	for i := range 12 {
		name := string(rune('a' + i))
		members[name] = patchinfo.Member{State: storage.StateScheduled}
		body.WriteString("<package>" + name + "</package>")
	}
	v := patchinfo.Check(patchinfo.CheckInput{Patchinfo: pi(t, body.String()), Members: members})
	if v.Action != patchinfo.ActionBlocked || len(v.Blocked) != 12 || !strings.HasSuffix(v.Details, ", ...") || strings.Count(v.Details, "(scheduled)") != 10 {
		t.Errorf("got %s %q (%d blockers)", v.Action, v.Details, len(v.Blocked))
	}
}

func bin(name, ver, arch string) bininfo.BinInfo {
	return bininfo.BinInfo{Name: name, Version: ver, Release: "1", Arch: arch, Filename: name + "-" + ver + "-1." + arch + ".rpm", SHA256: name + ver}
}

func TestPlanFreezesBinaries(t *testing.T) {
	p := pi(t, okBody)
	prev, err := patchinfo.Plan(nil, p, []string{"a"}, map[string][]bininfo.BinInfo{"a": {bin("a", "1", "x86_64")}})
	if err != nil {
		t.Fatal(err)
	}
	if got := patchinfo.NewUnits(prev, []string{"a", "b"}); strings.Join(got, ",") != "b" {
		t.Fatalf("new units %v", got)
	}
	// a was rebuilt to version 2 meanwhile: its frozen version 1 stays, b is new.
	cur := map[string][]bininfo.BinInfo{"a": {bin("a", "2", "x86_64")}, "b": {bin("b", "1", "x86_64"), bin("a", "1", "x86_64")}}
	next, err := patchinfo.Plan(prev, p, []string{"a", "b"}, cur)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, b := range next.Binaries() {
		names = append(names, b.Filename)
	}
	want := "a-1-1.x86_64.rpm,b-1-1.x86_64.rpm"
	if strings.Join(names, ",") != want {
		t.Errorf("binaries %v, want %s (a-1 kept, duplicate name taken once)", names, want)
	}
}

func TestPlanErrorsAndFilter(t *testing.T) {
	if _, err := patchinfo.Plan(nil, pi(t, okBody), []string{"a"}, nil); err == nil {
		t.Error("a new unit without current binaries must fail")
	}
	p := pi(t, okBody+`<binary>a</binary>`)
	s, err := patchinfo.Plan(nil, p, []string{"u"}, map[string][]bininfo.BinInfo{"u": {bin("a", "1", "x86_64"), bin("a-devel", "1", "x86_64")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Binaries()) != 1 || strings.Join(s.Filtered, ",") != "a-devel" {
		t.Errorf("binaries %v filtered %v", s.Binaries(), s.Filtered)
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	s := &patchinfo.Snapshot{Tree: "t", Issued: 5, Units: []patchinfo.UnitBinaries{{Unit: "a", Binaries: []bininfo.BinInfo{bin("a", "1", "src")}}}}
	data, err := s.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := patchinfo.ParseSnapshot(data)
	if err != nil || got.Tree != "t" || got.Issued != 5 || !got.Has("a") || got.Has("b") {
		t.Errorf("round trip: %+v %v", got, err)
	}
	if ub := got.UpdateBinaries(); len(ub) != 1 || ub[0].Arch != "src" {
		t.Errorf("update binaries %+v", ub)
	}
	if _, err := patchinfo.ParseSnapshot([]byte("{")); err == nil {
		t.Error("garbage must fail")
	}
}
