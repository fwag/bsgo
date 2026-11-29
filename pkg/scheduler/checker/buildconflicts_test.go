package checker_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/bininfo"
)

// TestBuildConflictsSteerTheExpansion checks that BuildConflicts keep a
// provider out of the build root, as with the "!dep" form the OBS source
// server hands to the scheduler (java-17-openjdk: BuildRequires java-devel >=
// 16, BuildConflicts java-devel >= 18, with java-21 around).
func TestBuildConflictsSteerTheExpansion(t *testing.T) {
	jdk := func(name, ver string) bininfo.BinInfo {
		b := binary(name, ver)
		b.Provides = []bininfo.Dep{{Name: "java-devel", Op: "=", EVR: ver}}
		return b
	}
	tests := []struct {
		name      string
		conflicts string
		want      string
	}{
		{"conflict excludes the newer provider", "BuildConflicts: java-devel >= 18\n", "jdk17"},
		{"conflict excludes the older provider", "BuildConflicts: java-devel < 18\n", "jdk21"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t, nil)
			for _, n := range []string{"jdk17", "jdk21"} {
				w.pkg(n, nil)
			}
			w.run()
			jobs := w.sink.take()
			if len(jobs) != 2 {
				t.Fatalf("want the two providers built first, got %d jobs", len(jobs))
			}
			for _, j := range jobs {
				w.finish(j, jdk(j.Package, strings.TrimPrefix(j.Package, "jdk")))
			}
			content := strings.Replace(spec("app", []string{"java-devel >= 16"}), "%description", tt.conflicts+"%description", 1)
			w.addPackage("app", map[string]string{"app.spec": content})
			w.run()
			var got []string
			for _, b := range w.wantJobs("app")[0].Bdeps {
				got = append(got, b.Name)
			}
			if !slices.Equal(got, []string{tt.want}) {
				t.Errorf("bdeps %v, want only %s", got, tt.want)
			}
		})
	}
}
