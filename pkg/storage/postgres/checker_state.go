package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/openSUSE/bsgo/pkg/storage"
)

// NextBuildCounters allocates B_CNT for one build; CI_CNT is the vrev of the
// package revision, carried by the key. Allocation is serialized per
// (project, package, flavor) with a transaction-level advisory lock and
// idempotent per key, so a retried scheduling pass reuses the counters of the
// first attempt.
func (s *PostgresStore) NextBuildCounters(ctx context.Context, key storage.CounterKey) (storage.BuildCounters, error) {
	if err := storage.ValidateCounterKey(key); err != nil {
		return storage.BuildCounters{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return storage.BuildCounters{}, fmt.Errorf("failed to begin counter transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	lock := "build_counters/" + key.Project + "/" + key.Package + "/" + key.Flavor
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", lock); err != nil {
		return storage.BuildCounters{}, fmt.Errorf("failed to lock build counters: %w", err)
	}
	var c storage.BuildCounters
	var stored *string
	err = tx.QueryRow(ctx, `
		SELECT ci_cnt, bcnt, versrel FROM build_counters
		WHERE project = $1 AND repo = $2 AND arch = $3 AND package = $4 AND flavor = $5
		  AND source_commit = $6 AND meta = $7`,
		key.Project, key.Repo, key.Arch, key.Package, key.Flavor, key.SourceCommit, key.Meta).Scan(&c.CI, &c.B, &stored)
	if err == nil && stored != nil {
		return c, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return storage.BuildCounters{}, fmt.Errorf("failed to read build counters: %w", err)
	}
	var versrel string
	if c.CI, c.B, versrel, err = nextCounters(ctx, tx, key); err != nil {
		return storage.BuildCounters{}, err
	}
	// A row written before revisions existed (stored without versrel) belongs
	// to a job that was never built, otherwise no new job is made for its key:
	// it is renumbered in place.
	_, err = tx.Exec(ctx, `
		INSERT INTO build_counters (project, repo, arch, package, flavor, source_commit, meta, ci_cnt, bcnt, versrel)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (project, repo, arch, package, flavor, source_commit, meta)
		DO UPDATE SET ci_cnt = EXCLUDED.ci_cnt, bcnt = EXCLUDED.bcnt, versrel = EXCLUDED.versrel`,
		key.Project, key.Repo, key.Arch, key.Package, key.Flavor, key.SourceCommit, key.Meta, c.CI, c.B, versrel)
	if err != nil {
		return storage.BuildCounters{}, fmt.Errorf("failed to store build counters: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return storage.BuildCounters{}, fmt.Errorf("failed to commit build counters: %w", err)
	}
	return c, nil
}

// nextCounters is CI_CNT and B_CNT for a new build. CI is the key's, raised
// to the highest CI of the builds made before revisions existed when that is
// higher, so the release never goes below an installed one. B is one above the
// highest of the same versrel in the (project, repo, arch) (OBS nextbcnt) and,
// when CI equals the legacy CI, above the legacy builds of it too.
func nextCounters(ctx context.Context, tx pgx.Tx, key storage.CounterKey) (ci, b int, versrel string, err error) {
	var legacyCI int
	err = tx.QueryRow(ctx, `
		SELECT COALESCE(max(ci_cnt), 0) FROM build_counters
		WHERE project = $1 AND package = $2 AND flavor = $3 AND versrel IS NULL`,
		key.Project, key.Package, key.Flavor).Scan(&legacyCI)
	if err != nil {
		return 0, 0, "", fmt.Errorf("failed to read legacy build counters: %w", err)
	}
	ci, versrel = key.CI, key.Versrel
	if ci < legacyCI {
		ci, versrel = legacyCI, key.WithCI(legacyCI)
	}
	var legacyB int
	err = tx.QueryRow(ctx, `
		SELECT
			(SELECT COALESCE(max(bcnt), 0) FROM build_counters
				WHERE project = $1 AND repo = $2 AND arch = $3 AND package = $4 AND flavor = $5 AND versrel = $6),
			(SELECT COALESCE(max(bcnt), 0) FROM build_counters
				WHERE project = $1 AND repo = $2 AND arch = $3 AND package = $4 AND flavor = $5
				  AND versrel IS NULL AND ci_cnt = $7)`,
		key.Project, key.Repo, key.Arch, key.Package, key.Flavor, versrel, legacyCI).Scan(&b, &legacyB)
	if err != nil {
		return 0, 0, "", fmt.Errorf("failed to compute build counters: %w", err)
	}
	b++
	if ci == legacyCI {
		b = max(b, legacyB+1)
	}
	return ci, b, versrel, nil
}

// RequestForcedRebuild records a forced rebuild request; repeating it keeps the request and takes the latest priority.
func (s *PostgresStore) RequestForcedRebuild(ctx context.Context, req storage.ForcedRebuild) error {
	if req.Project == "" || req.Package == "" {
		return fmt.Errorf("forced rebuild requires project and package")
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO build_force (project, repo, arch, package, flavor, priority)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (project, repo, arch, package, flavor) DO UPDATE SET priority = EXCLUDED.priority`,
		req.Project, req.Repo, req.Arch, req.Package, req.Flavor, req.Priority)
	if err != nil {
		return fmt.Errorf("failed to record forced rebuild: %w", err)
	}
	return nil
}

// ListForcedRebuilds returns the pending forced rebuild requests of a project.
func (s *PostgresStore) ListForcedRebuilds(ctx context.Context, project string) ([]storage.ForcedRebuild, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT project, repo, arch, package, flavor, priority, requested_at
		FROM build_force WHERE project = $1 ORDER BY requested_at, package, flavor`, project)
	if err != nil {
		return nil, fmt.Errorf("failed to list forced rebuilds: %w", err)
	}
	defer rows.Close()
	var out []storage.ForcedRebuild
	for rows.Next() {
		var f storage.ForcedRebuild
		if err := rows.Scan(&f.Project, &f.Repo, &f.Arch, &f.Package, &f.Flavor, &f.Priority, &f.RequestedAt); err != nil {
			return nil, fmt.Errorf("failed to scan forced rebuild: %w", err)
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate forced rebuilds: %w", err)
	}
	return out, nil
}

// ClearForcedRebuilds removes the requests covering the given units.
func (s *PostgresStore) ClearForcedRebuilds(ctx context.Context, project, repo, arch string, units []storage.UnitRef) error {
	for _, u := range units {
		_, err := s.pool.Exec(ctx, `
			DELETE FROM build_force
			WHERE project = $1 AND package = $2 AND flavor = $3
			  AND (repo = '' OR repo = $4) AND (arch = '' OR arch = $5)`,
			project, u.Package, u.Flavor, repo, arch)
		if err != nil {
			return fmt.Errorf("failed to clear forced rebuild: %w", err)
		}
	}
	return nil
}

// SaveBuildRepoIndex inserts or replaces the index pointer of one prpa.
func (s *PostgresStore) SaveBuildRepoIndex(ctx context.Context, idx *storage.BuildRepoIndex) error {
	if err := storage.ValidateBuildRepoIndex(idx); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO build_repo_index (project, repo, arch, content_hash, solv_key, entries_key, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, NOW())
		ON CONFLICT (project, repo, arch) DO UPDATE SET
			content_hash = EXCLUDED.content_hash,
			solv_key = EXCLUDED.solv_key,
			entries_key = EXCLUDED.entries_key,
			updated_at = NOW()`,
		idx.Project, idx.Repo, idx.Arch, idx.ContentHash, idx.SolvKey, idx.EntriesKey)
	if err != nil {
		return fmt.Errorf("failed to save build repo index: %w", err)
	}
	return nil
}

// SwapBuildRepoIndex moves the index pointer of one prpa only when its
// content hash is still prevHash (empty: the row must not exist).
func (s *PostgresStore) SwapBuildRepoIndex(ctx context.Context, idx *storage.BuildRepoIndex, prevHash string) (bool, error) {
	if err := storage.ValidateBuildRepoIndex(idx); err != nil {
		return false, err
	}
	query := `
		UPDATE build_repo_index
		SET content_hash = $4, solv_key = $5, entries_key = $6, updated_at = NOW()
		WHERE project = $1 AND repo = $2 AND arch = $3 AND content_hash = $7`
	args := []any{idx.Project, idx.Repo, idx.Arch, idx.ContentHash, idx.SolvKey, idx.EntriesKey, prevHash}
	if prevHash == "" {
		query = `
			INSERT INTO build_repo_index (project, repo, arch, content_hash, solv_key, entries_key, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, NOW())
			ON CONFLICT (project, repo, arch) DO NOTHING`
		args = args[:6]
	}
	tag, err := s.pool.Exec(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("failed to swap build repo index: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ListBuildRepoIndexes returns every index pointer ordered by project, repo and arch.
func (s *PostgresStore) ListBuildRepoIndexes(ctx context.Context) ([]*storage.BuildRepoIndex, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT project, repo, arch, content_hash, solv_key, entries_key, updated_at
		FROM build_repo_index ORDER BY project, repo, arch`)
	if err != nil {
		return nil, fmt.Errorf("failed to list build repo indexes: %w", err)
	}
	defer rows.Close()
	var out []*storage.BuildRepoIndex
	for rows.Next() {
		var idx storage.BuildRepoIndex
		if err := rows.Scan(&idx.Project, &idx.Repo, &idx.Arch, &idx.ContentHash, &idx.SolvKey, &idx.EntriesKey, &idx.UpdatedAt); err != nil {
			return nil, fmt.Errorf("failed to read build repo index: %w", err)
		}
		out = append(out, &idx)
	}
	return out, rows.Err()
}

// GetBuildRepoIndex returns the index pointer of one prpa or storage.ErrNotFound.
func (s *PostgresStore) GetBuildRepoIndex(ctx context.Context, project, repo, arch string) (*storage.BuildRepoIndex, error) {
	var idx storage.BuildRepoIndex
	err := s.pool.QueryRow(ctx, `
		SELECT project, repo, arch, content_hash, solv_key, entries_key, updated_at
		FROM build_repo_index WHERE project = $1 AND repo = $2 AND arch = $3`, project, repo, arch).
		Scan(&idx.Project, &idx.Repo, &idx.Arch, &idx.ContentHash, &idx.SolvKey, &idx.EntriesKey, &idx.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, storage.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read build repo index: %w", err)
	}
	return &idx, nil
}
