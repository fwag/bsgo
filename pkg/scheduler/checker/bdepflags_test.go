package checker_test

import (
	"testing"

	"github.com/openSUSE/bsgo/pkg/bininfo"
	"github.com/openSUSE/bsgo/pkg/manifest"
	"github.com/openSUSE/bsgo/pkg/scheduler/checker"
)

// A package named in Preinstall, VMinstall and the build dependencies is one
// bdep carrying all flags, like the single rpmlist entry of OBS
// (BSSched::BuildJob::create keeps one entry per name).
func TestBdepsAreOnePerNameWithMergedFlags(t *testing.T) {
	tests := []struct {
		name         string
		pre, vm      []string
		requires     []string
		wantNames    []string
		wantPre      map[string]bool
		wantVMInstal map[string]bool
	}{
		{"preinstall and vminstall of one package", []string{"lua", "base"}, []string{"lua"}, []string{"lib"},
			[]string{"lua", "base", "lib"}, map[string]bool{"lua": true, "base": true}, map[string]bool{"lua": true}},
		{"also a build dependency", []string{"lua"}, []string{"lua"}, []string{"lua", "lib"},
			[]string{"lua", "lib"}, map[string]bool{"lua": true}, map[string]bool{"lua": true}},
		{"vminstall only", nil, []string{"lua"}, []string{"lua"},
			[]string{"lua"}, nil, map[string]bool{"lua": true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			boot := []bininfo.BinInfo{binary("lua", "1"), binary("base", "1"), binary("lib", "1")}
			w := newWorld(t, boot, func(w *world) {
				w.prj.PublicConfig = &manifest.ProjectConfig{Preinstall: tt.pre, VMinstall: tt.vm}
			})
			w.addPackage("app", map[string]string{"app.spec": spec("app", tt.requires)})
			w.run()
			bdeps := w.wantJobs("app")[0].Bdeps

			seen := map[string]bool{}
			for _, b := range bdeps {
				if seen[b.Name] {
					t.Errorf("bdep %s listed twice in %+v", b.Name, bdeps)
				}
				seen[b.Name] = true
				if b.Preinstall != tt.wantPre[b.Name] || b.VMInstall != tt.wantVMInstal[b.Name] {
					t.Errorf("%s: preinstall %v vminstall %v", b.Name, b.Preinstall, b.VMInstall)
				}
			}
			if len(bdeps) != len(tt.wantNames) {
				t.Errorf("%d bdeps, want %v", len(bdeps), tt.wantNames)
			}
			for i, n := range tt.wantNames {
				if i < len(bdeps) && bdeps[i].Name != n {
					t.Errorf("bdep %d is %s, want %s (preinstalls, vminstalls, then the rest)", i, bdeps[i].Name, n)
				}
			}
		})
	}
}

// The meta expansion and the build environment are separate solver runs: a
// support package installed up front can satisfy a transitive dependency with
// another provider than the preferred one the meta picked (daps on SLFO:
// python3-base pulls python313-base before inkscape's python(abi) is
// resolved to the preferred python311-base). Like OBS, the job installs the
// union: the meta's package keeps its checksum and meta flag.
func TestBdepsIncludeMetaPackagesOutsideBuildEnvironment(t *testing.T) {
	impl := func(name string) bininfo.BinInfo {
		b := binary(name, "1")
		b.Provides = []bininfo.Dep{{Name: "virt"}}
		return b
	}
	mid := binary("mid", "1")
	mid.Requires = []bininfo.Dep{{Name: "virt"}}
	supp := binary("supp", "1")
	supp.Requires = []bininfo.Dep{{Name: "z-impl"}}
	boot := []bininfo.BinInfo{impl("a-impl"), impl("z-impl"), mid, supp}
	w := newWorld(t, boot, func(w *world) {
		w.prj.PublicConfig = &manifest.ProjectConfig{Support: []string{"supp"}, Prefer: []string{"a-impl"}}
	})
	w.addPackage("app", map[string]string{"app.spec": spec("app", []string{"mid"})})
	w.run()
	got := map[string]checker.Bdep{}
	for _, b := range w.wantJobs("app")[0].Bdeps {
		if b.Name == "" || b.SHA256 == "" || b.Source.URL == "" {
			t.Errorf("bdep without name, checksum or source: %+v", b)
		}
		got[b.Name] = b
	}
	if a, ok := got["a-impl"]; !ok || a.NotMeta {
		t.Errorf("a-impl (meta only) = %+v, want a meta bdep", a)
	}
	if z, ok := got["z-impl"]; !ok || !z.NotMeta {
		t.Errorf("z-impl (build only) = %+v, want a notmeta bdep", z)
	}
}
