package postgres

import (
	"context"
	"fmt"

	"github.com/openSUSE/bsgo/pkg/storage"
)

// SetGenBuildReqs stores the generated build requires of a unit, replacing
// earlier ones.
func (s *PostgresStore) SetGenBuildReqs(ctx context.Context, g *storage.GenBuildReqs) error {
	if err := storage.ValidateGenBuildReqs(g); err != nil {
		return err
	}
	reqs := g.Requires
	if reqs == nil {
		reqs = []string{}
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO gen_build_reqs (project, repo, arch, package, flavor, source_commit, digest, requires)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (project, repo, arch, package, flavor) DO UPDATE SET
			source_commit = EXCLUDED.source_commit, digest = EXCLUDED.digest,
			requires = EXCLUDED.requires, updated_at = NOW()`,
		g.Project, g.Repo, g.Arch, g.Package, g.Flavor, g.SourceCommit, g.Digest, reqs)
	if err != nil {
		return fmt.Errorf("failed to store generated build requires: %w", err)
	}
	return nil
}

// ListGenBuildReqs returns the generated build requires of the units of one prpa.
func (s *PostgresStore) ListGenBuildReqs(ctx context.Context, project, repo, arch string) ([]*storage.GenBuildReqs, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT package, flavor, source_commit, digest, requires FROM gen_build_reqs
		WHERE project = $1 AND repo = $2 AND arch = $3 ORDER BY package, flavor`, project, repo, arch)
	if err != nil {
		return nil, fmt.Errorf("failed to list generated build requires: %w", err)
	}
	defer rows.Close()
	var out []*storage.GenBuildReqs
	for rows.Next() {
		g := &storage.GenBuildReqs{Project: project, Repo: repo, Arch: arch}
		if err := rows.Scan(&g.Package, &g.Flavor, &g.SourceCommit, &g.Digest, &g.Requires); err != nil {
			return nil, fmt.Errorf("failed to scan generated build requires: %w", err)
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate generated build requires: %w", err)
	}
	return out, nil
}
