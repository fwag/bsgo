-- +goose Up
-- Build requires a recipe generated at build time (%generate_buildrequires),
-- the OBS ":genbuildreqs" of a repository. The worker reports them, the
-- checker adds them to the build dependencies of the unit's next job. They
-- apply to the source commit they were generated for only.
CREATE TABLE IF NOT EXISTS gen_build_reqs (
    project       VARCHAR(128) NOT NULL,
    repo          VARCHAR(128) NOT NULL,
    arch          VARCHAR(64)  NOT NULL,
    package       VARCHAR(256) NOT NULL,
    flavor        VARCHAR(128) NOT NULL DEFAULT '',
    source_commit VARCHAR(64)  NOT NULL,
    digest        VARCHAR(64)  NOT NULL,
    requires      TEXT[]       NOT NULL DEFAULT '{}',
    updated_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    PRIMARY KEY (project, repo, arch, package, flavor)
);

-- +goose Down
DROP TABLE IF EXISTS gen_build_reqs;
