package storage

import (
	"context"
	"fmt"
)

// GenBuildReqs are the build requires a recipe generated at build time
// (%generate_buildrequires) for one unit, the _generated_buildreqs of OBS.
// The checker adds them to the build dependencies of the unit's next job.
type GenBuildReqs struct {
	Project string `json:"project"`
	Repo    string `json:"repo"`
	Arch    string `json:"arch"`
	Package string `json:"package"`
	Flavor  string `json:"flavor,omitempty"`
	// SourceCommit is the commit the requires were generated for (the
	// verifymd5 of OBS): requires of another commit do not apply.
	SourceCommit string `json:"source_commit"`
	// Digest identifies Requires (v1.GenBuildReqsDigest); the job carries it
	// so the worker can tell a run made with these requires from one made
	// without.
	Digest   string   `json:"digest"`
	Requires []string `json:"requires"`
}

// DetailsGenBuildReqs is the details text of a unit whose job ended because
// the recipe generated build requires: the checker builds it again with them.
// The unit is not built, whatever it was built with before.
const DetailsGenBuildReqs = "generated build requires changed, to be scheduled again"

// ValidateGenBuildReqs checks that a row is complete.
func ValidateGenBuildReqs(g *GenBuildReqs) error {
	if g.Project == "" || g.Repo == "" || g.Arch == "" || g.Package == "" || g.SourceCommit == "" || g.Digest == "" {
		return fmt.Errorf("generated build requires need project, repo, arch, package, source commit and digest")
	}
	return nil
}

func genBuildReqsKey(g *GenBuildReqs) string {
	return g.Project + "\x00" + g.Repo + "\x00" + g.Arch + "\x00" + g.Package + "\x00" + g.Flavor
}

// SetGenBuildReqs implements Store.
func (s *MemoryStore) SetGenBuildReqs(_ context.Context, g *GenBuildReqs) error {
	if err := ValidateGenBuildReqs(g); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *g
	cp.Requires = append([]string(nil), g.Requires...)
	if s.genreqs == nil {
		s.genreqs = map[string]*GenBuildReqs{}
	}
	s.genreqs[genBuildReqsKey(g)] = &cp
	return nil
}

// ListGenBuildReqs implements Store.
func (s *MemoryStore) ListGenBuildReqs(_ context.Context, project, repo, arch string) ([]*GenBuildReqs, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*GenBuildReqs
	for _, g := range s.genreqs {
		if g.Project == project && g.Repo == repo && g.Arch == arch {
			cp := *g
			cp.Requires = append([]string(nil), g.Requires...)
			out = append(out, &cp)
		}
	}
	return out, nil
}
