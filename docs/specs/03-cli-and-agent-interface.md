# Specification: Modern CLI and Agent Interface

This document formalizes the design and contracts for the `bsgo` Command-Line Interface and Agent Integration, validated by the working prototype in `prototype/cli/`.

---

## 1. Dual-Mode Execution Philosophy

The `bsgo` CLI is built on a strict **Dual-Mode Contract**:
1. **Interactive Human Mode (TTY Default)**:
   - Rich terminal aesthetics powered by Charm (`bubbletea` and `lipgloss`).
   - Visual status badges (`● SUCCEEDED`, `◐ BUILDING`, `○ PENDING`, `✖ FAILED`).
   - Live dashboard (`bsgo watch <project>`) of the persisted build state with `--once`, `--json` and `--history` for agents.
2. **Machine & Agent Mode (`--json`)**:
   - Deterministic JSON output streams on `stdout`.
   - **Zero ANSI escape sequences**, zero spinners, zero progress bars, and zero interactive prompts.
   - Error details and diagnostics isolated to `stderr`.
   - Optimized for CI pipelines, `jq`, and LLM agents.
3. **Quiet Mode (`-q`, `--quiet`)**:
   - Emits only the primary identifier or status token (e.g. `job-5a6b7c`), enabling clean shell scripting:
     ```bash
     JOB_ID=$(bsgo package trigger openSUSE:Factory/chromium -q)
     ```

---

## 2. Command Taxonomy & Structure

```
bsgo
├── project
│   ├── list                            List all accessible projects
│   ├── show <project>                  Show targets, repositories, and metadata
│   ├── convert-obs                     Convert an OBS _meta + prjconf into project.yaml (offline)
│   ├── import-obs-git                  Import an OBS project kept in a git superproject (offline)
│   ├── apply <dir>                     Upsert project.yaml and all package manifests of a directory
│   ├── dependency list <project>       List the dependencies of a target with their archs
│   ├── dependency set <project>        Restrict a dependency to some architectures
│   ├── dependency remove <project>     Remove a named dependency (e.g. the Bootstrap Dependency)
│   └── signkey sslcert <project>       Print the project certificate (_projectcert.crt) of the signing key
├── package
│   ├── list <project>                  List packages within a project
│   ├── show <project/package>          Inspect manifest, git source, and shard path
│   ├── buildlog <project/package>      Build log of the current or last job (osc buildlog)
│   ├── buildinfo <project/package>     What the last job was built with (osc buildinfo)
│   ├── trigger <project/package>       Force a rebuild (--commit <sha>, --priority high|med|low)
│   └── set-resources <project/package> Update worker VM limits (API-assisted Git commit)
├── patchinfo
│   ├── add <project> <dir>             Add one patchinfo directory of a project git (--repo, --ref, --yes | --dry-run)
│   ├── list <project>                  Patchinfos with incident, category, rating and build states
│   └── show <project> <name>           Parsed patchinfo, states and the rendered updateinfo.xml
├── admin
│   └── rsasign-allow [<project> <package>]  Show the rsasign allow-list, or check one unit
├── build
│   ├── status <job-id>                 Inspect job state, worker assignment, and timings
│   ├── logs <job-id> [-f]              Stored log of a finished job, or live with -f
│   └── cancel <job-id>                 Dispatch abort signal to cancel active build
└── watch <project>                     Live build-state TUI (--once, --history, --json)
```

`--priority` of `package trigger` and of `admin trigger --force` is the dispatch
tier of the forced rebuild: `high` adds 20000 to the job's dispatch priority
(above any computed priority), `med` adds 5000, `low` adds nothing (default of
`package trigger`; `admin trigger` defaults to `high`). A job already queued is
re-prioritised. Without `--force` the tier only selects the NATS subject.

---

## 3. API-Assisted GitOps Abstraction

A critical discovery of this prototype is how the CLI abstracts away the underlying 2-character hex hash sharding (`packages/xx/<package>.yaml`):

- **The Problem**: Requiring users or agents to manually compute `sha256("chromium")[:2]` = `packages/dd/chromium.yaml`, edit YAML, branch, commit, and push makes basic CLI operations clunky.
- **The Solution**:
  When a user or agent invokes:
  ```bash
  bsgo package set-resources openSUSE:Factory/chromium --memory 64Gi --vcpus 32
  ```
  The CLI calls the control plane API. The API resolves the shard, updates the manifest, creates a signed Git commit, and pushes to the project repository.
  
  **Machine response with `--json`**:
  ```json
  {
    "status": "COMMITTED",
    "project": "openSUSE:Factory",
    "package": "chromium",
    "manifest": "packages/dd/chromium.yaml",
    "git_commit": "a9b8c7d6e5f4a3b2c1d0e9f8a7b6c5d4e3f2a1b0",
    "author": "agent@infra.local",
    "new_resources": {
      "memory": "64Gi",
      "vcpus": 32,
      "disk": "100Gi",
      "timeout": "8h"
    }
  }
  ```

### 3.1 Offline OBS Conversion (`bsgo project convert-obs`)

```bash
bsgo project convert-obs --meta <_meta> --prjconf <_config> [--out project.yaml]
                         [--verify-arch <arch>...] [--dry-run] [--force] [--no-verify] [--json]
```

Converts an OBS project (the `_meta` XML and the project configuration) into a `project.yaml` (ADR 0010). It needs no control plane and is non-interactive.

- Conditionals are never flattened. `%if 0%{?_is_in_project}` maps to `protected_config`, `%if 0%{?_is_this_project}` to `private_config`, `%ifarch` to `arch_config.<arch>`, `%if "%_repository" == "<r>"` to `targets.<r>.config`, top-level `%define` to `defines` (ordered), `Macros:` bodies to `macros`. Everything else, and anything the fixed render order would reorder, stays verbatim in `raw_config`.
- Unless `--no-verify` is given, the round-trip gate runs first (every repository, every architecture of `_meta` plus `--verify-arch`, and the consumers: the project, a subproject, a foreign project). On failure the command exits non-zero and writes nothing.
- Output goes to `--out`, or to stdout when `--out` is omitted. `--out` is not overwritten without `--force`; `--dry-run` converts and verifies without writing.
- With `--json`, stdout carries exactly one JSON document and nothing else: `{"out", "dry_run", "verified", "report", "manifest"}` (`manifest` only when `--out` is omitted). `report` has `structured_statements`, `raw_fragments`, `raw_lines`, `order_moves`, `raw_by_reason`, `dropped_comments`, and `raw[]` entries with `scope`, `line`, `lines`, `reason`, `excerpt`. Human summaries go to stderr, never mixed into stdout.

Example:

```bash
bsgo project convert-obs --meta SUSE_SLFO_1.2.meta.xml --prjconf SUSE_SLFO_1.2.prjconf \
  --out project.yaml --json | jq '.report.raw_by_reason'
```

### 3.2 Offline Import from a Git Superproject (`bsgo project import-obs-git`)

```bash
bsgo project import-obs-git --repo <git dir> --ref <branch|commit> --out <dir> [--meta <_meta>]
        [--prjconf-path _config] [--gitea-base <url>] [--default-branch <b>]
        [--bootstrap-url <url> --bootstrap-name <name> --bootstrap-targets <t>... [--bootstrap-archs <arch>...]]
        [--verify-arch <arch>...] [--dry-run] [--force] [--no-verify] [--json]
```

Reads a superproject such as `products/SLFO` with git plumbing only (`rev-parse`, `ls-tree`, `show`; submodule directories may be empty) and writes `<out>/project.yaml` (same code path and round-trip gate as `convert-obs`) and one `<out>/packages/xx/<pkg>.yaml` per mode-160000 tree entry (`xx` per ADR 0001).

- Package manifests hold the git URL from `.gitmodules` (relative URLs resolve against `--gitea-base`, else the `origin` remote of `--repo`, with git semantics), the `.gitmodules` branch (or `--default-branch`, else unset), and the full pinned commit id. They contain no `recipe` (auto-detected) and no `resources` (nothing in the source defines them); `build.enabled` is true. Per-package exclusions stay in the project's `build_flags` (`excludebuild:`).
- `--bootstrap-url`, `--bootstrap-name` and `--bootstrap-targets` append a `url` dependency with that `name` after the project's own path entries on each listed target (Bootstrap Dependency). There is no default target. `--bootstrap-archs` (needs `--bootstrap-url`) restricts it to those architectures of the listed targets, sorted and deduplicated; without it the dependency applies to every architecture.
- Packages in `.gitmodules` but not in the tree, or the reverse, are skipped with a diagnostic on stderr and listed in the JSON report (`packages.missing_in_tree`, `packages.missing_in_gitmodules`, `packages.skipped`).
- `--json` prints one document `{"out","dry_run","project","verified","report","packages"}`; `project.yaml` is not overwritten without `--force`.

### 3.2a Project Status (`bsgo project status`)

```bash
bsgo project status <project> [--repo <repo>] [--arch <arch>] [--state <state>] [--limit N | --all] [--verbose] [--json]
```

Prints the per-state package counts (including `dispatching`), the repository state of every repository and architecture, and lists of building, failing, unresolvable, blocked and broken packages. A list shows at most `--limit` packages (default 15; `0` or `--all` lists every package) and says how many are hidden, for example `Blocked packages (15 of 1499 shown; use --all or --limit N)`; a complete list reads `Blocked packages (3)`. `--verbose` adds the full reason below each blocked package (see "Blocked reasons"). With `--json` stdout carries one document that is always complete (all packages, no cropping, independent of `--limit`, `--all` and `--verbose`): `counts`, the legacy summary counters, `repositories: [{"repo", "arch", "state", "details"}]` and `packages[]`; a blocked package carries its structured reason in `blocked`. Repository states are `broken`, `building`, `blocked`, `finished`, `publishing`, `published` and `unpublished` (see spec 02, "Repository state"); `repositories` lists only repositories for which the backend recorded a state and is `[]` otherwise.

### 3.2b Blocked Reasons and `bsgo package why`

A `blocked` package waits for source packages, not for binary packages. The `details` text keeps the OBS prefix and names the producing source packages (multibuild flavors as `pkg:flavor`) with their own state, sorted by name, at most three, then `+N more`:

```
blocked: libxml2 (building), perl (scheduled) +3 more
blocked: dependency cycle not finished (gcc15 building)
```

A producer that is itself built (often `succeeded`) is still not ready while another member of its dependency cycle is scheduled or building (OBS rule: consumers wait until the whole cycle is quiet). The checker reports that as one `dependency cycle not finished (...)` item per cycle naming the members that are in flight (at most three, then `+N more`), instead of the held members. Producers that are not ready by themselves are listed before cycles. Unresolvable packages keep the OBS texts (`nothing provides X needed by Y`).

The complete reason is stored in `package_build_state.blocked` (JSONB, migration 00014) and the row is rewritten whenever it changes, even when the shortened `details` do not. It is exposed as `blocked` in `bsgo project status --json` and `bsgo package why --json`:

```json
{"producers": [{"unit": "libxml2", "state": "building", "binaries": ["libxml2-devel"]}],
 "cycles": [{"held": [{"unit": "zlib", "state": "succeeded", "binaries": ["zlib-devel"]}],
             "in_flight": [{"unit": "gcc15", "state": "building"}]}]}
```

```bash
bsgo package why <project>/<package>[:<flavor>] [--repo <repo>] [--arch <arch>] [--json]
```

Explains the state of one package for every repository and architecture that has a row (the filters narrow it; no row is an error):

| State | Explanation |
|-------|-------------|
| `blocked` | every blocking binary, its producing source package and that package's state; `cycle_only` marks producers held only by their cycle together with the `cycle_in_flight` members |
| `unresolvable` | `missing[]` (`requirement`, `needed_by`) and `problems[]` for other solver messages |
| `scheduled` | `schedule_reason` (`new build`, `source change`, `meta change`, `forced rebuild`) |
| other | the stored `details` |

`--json` prints `{"project","package","flavor","entries":[{"repo","arch","state","details","updated_at","blocked_by","blocked","missing","problems","schedule_reason","source_commit","built_commit","meta","built_meta"}]}`; errors go to stderr. `-q` prints one `repo/arch state` line per entry. Rows written before migration 00014 have no structured reason until the next checker pass.

### 3.3 Applying a Project Directory (`bsgo project apply`)

```bash
bsgo project apply <dir> [--dry-run] [--json]
```

Upserts `<dir>/project.yaml` and every `packages/**/*.yaml`. Each package must sit at its shard path. All files are tried; failures are listed (`failures[]` with `file` and `error`) and the exit code is non-zero if any occurred. `--dry-run` only validates.

### 3.4 Removing a Dependency (`bsgo project dependency remove`)

```bash
bsgo project dependency remove <project> --target <target> --name <name> [--yes] [--dry-run] [--json]
```

Removes the dependency with that `name` from one target of the stored project (used to drop the Bootstrap Dependency). Requires `--yes` unless `--dry-run`. Fails if the project, target or name does not exist.

### 3.5 Per-architecture Dependencies (`bsgo project dependency set` / `list`)

```bash
bsgo project dependency set <project> --target <target> --name <key> (--archs a[,b] | --all-archs) [--yes] [--dry-run] [--json]
bsgo project dependency list <project> --target <target> [--json]
```

`set` restricts one dependency to some architectures of its target (OBS `<download arch>` equivalent); `--all-archs` lifts the restriction. `--name` matches the entry key: its `name`, else its `url`, else `project/target`. Exactly one of `--archs` and `--all-archs` is required; `--yes` is required unless `--dry-run`. The modified project is validated before it is stored.

Only the package pool and the dirty-marking of dependents are restricted; the project configuration of the dependency is still layered for every architecture. Under `rebuild: local` units that already succeeded are kept; under `transitive`/`direct` units built against binaries of a dependency that leaves their pool are rebuilt. The running server picks the change up at its next project resync or restart.

`set --json` prints `{"project","target","name","archs","previous_archs","changed","dry_run"}`; an empty `archs` array means every architecture and arrays are never null. `list --json` prints `{"project","target","architectures","dependencies":[{"key","kind","url","project","target","type","archs"}]}`.

### 3.6 Project Certificate (`bsgo project signkey sslcert`)

```bash
bsgo project signkey sslcert <project> [--flavor default] [--json | --quiet]
```

Prints the fingerprint of the key that signs `<project>` (key inheritance along the namespace, as for RPM signing) and the PEM X.509 certificate derived from it by `bsgo-signd` (`CERT`, spec 05): the `_projectcert.crt` that builds with `# needssslcertforbuild` receive (plan 07). Read-only: it never creates a key, a project without a key is an error on stderr and exit status 1. The command talks to bsgo-signd directly (`SIGND_ADDR`, default `127.0.0.1:5167`; mTLS with `SIGND_TLS_CERT`, `SIGND_TLS_KEY`, `SIGND_SERVER_CA`). `--json` prints one object `{"project","flavor","fingerprint","certificate"}`; `--quiet` prints the PEM only.

### 3.7 rsasign Allow-list (`bsgo admin rsasign-allow`)

```bash
bsgo admin rsasign-allow [--rsasign-allow <project pattern>=<pkg glob>[,<pkg glob>...]]... [--json]
bsgo admin rsasign-allow <project> <package> [--json]
```

The allow-list of units whose builds may obtain rsasign signatures (plan 07, D3) is operator configuration of `bsgo-server` (`--rsasign-allow`, `BSGO_RSASIGN_ALLOW`), not project data and not stored anywhere, so there is no server endpoint to query. The command computes the list with the same code from the built-in rules, `BSGO_RSASIGN_ALLOW` of its own process and its own `--rsasign-allow` flags: run it with the environment of the server to see what the server enforces. `--json` prints `{"entries":[{"project","packages","source"}]}` (`source` is `default` or `config`, `[]` when nothing is allowed); with a project and a package it prints `{"project","package","allowed"}`.

### 3.8 Build Log and Build Info (`bsgo package buildlog` / `buildinfo`, `bsgo job logs`)

```bash
bsgo job logs <job-id> [--follow] [--server <url>] [--json]
bsgo package buildlog <project>/<package>[:<flavor>] [--repo <repo>] [--arch <arch>] [--job <id>] [--last-lines N] [--follow] [--server <url>] [--json]
bsgo package buildinfo <project>/<package>[:<flavor>] [--repo <repo>] [--arch <arch>] [--job <id>] [--json]
```

At the end of every job, failed ones included, the worker uploads `build.log` and the `BuildJob` it ran (`_buildjob.json`) to `jobs/<job-id>/` in the artifact bucket. The log endpoint of `bsgo-server` (`GET /api/v1/jobs/<id>/logs`, server-sent events) replays the archived log and ends the response: an archived log means the job is finished. Without an archived log it answers `404` unless `?follow=1` is given, which streams the live NATS subject `bsgo.logs.<id>` until the client leaves. `job logs` therefore prints a finished job at once and exits; `-f` is for running jobs. With `--json` every line is `{"job_id","log"}` on stdout.

`package buildlog` is `osc buildlog <project> <package> <repository> <arch>`: it takes the `job_id` of the unit from `package_build_state` (for `--repo` and `--arch`, which may be omitted when the unit is built in one place; several candidates are an error listing them), or `--job`. A unit whose state is `dispatching`, `building` or `signing` is followed live. `--last-lines N` (`osc buildlog -l N`) prints the tail of a stored log and cannot be combined with `--follow`.

`package buildinfo` is `osc buildinfo` for the job that ran: job id, git URL, commit, recipe, versrel, release, meta, SHA-256 of the build config, resources and the ordered `bdeps` (`nevra`, `origin` as `repo:<s3 key>` or `url:<bootstrap URL>`, `sha256`, and the flags preinstall, vminstall, runscripts, noinstall, installonly). It reads `jobs/<job-id>/_buildjob.json` from the object store (`S3_ENDPOINT`, `S3_BUCKET`). A job from before the worker stored the record has none; the command says so and suggests a rebuild (`package trigger`). `--json` is one deterministic document without ANSI escapes: `{"project","package","flavor","repo","arch","job_id","state","git_url","branch","source_commit","recipe","versrel","release","meta","config_sha256","disturl","archpath","build_type","build_engine","followup","created_at","resources","bdeps":[...]}`.

### 3.9 Patchinfos (`bsgo patchinfo add` / `list` / `show`, plan 08)

```bash
bsgo patchinfo add <project> <dir> --repo <git-dir> --ref <ref> [--git-url <url>] [--branch <b>] (--yes | --dry-run) [--json]
bsgo patchinfo list <project> [--repo r] [--arch a] [--state s] [--json]
bsgo patchinfo show <project> <name> [--repo r] [--arch a] [--json]
```

`add` reads one top-level directory of the project git with git plumbing (`rev-parse <ref>:<dir>`, `ls-tree`, `show`), parses and verifies its `_patchinfo` (a directory with files other than `_patchinfo` and `_scmsync.obsinfo`, or a bad patchinfo, is refused) and upserts one package manifest with the verbatim XML and the tree id (spec 01, section 2). The project manifest is not touched, so the dependencies added by an earlier import stay, and a later `project apply` of an import directory does not remove the package. `--git-url` defaults to the origin remote of `--repo`. Requires `--yes` unless `--dry-run`; `--json` prints `{"project","package","tree","git","incident","category","packages","dry_run"}`.

The checker decides a patchinfo unit after all other units, in OBS order (`BSSched::BuildJob::Patchinfo::check`): `broken` for a bad or stopped patchinfo, a missing category, `ptf`, a `releasetarget`, no `seperate_build_arch` (not supported yet) or a listed package that does not exist (`missing packages: ...`); the unit is `done` when its last build used the current tree (a rebuilt listed package never rebuilds it); `blocked` while a listed package is not succeeded (`blocked: <pkg> (<state>)`, visible with `package why`); `excluded` when every listed package is excluded (`no package enabled`); `broken` (`no binaries found`) when nothing can be copied. Otherwise the server builds it, without a worker, and the row becomes `succeeded` (a build error leaves it `blocked` and is retried). The build freezes the binaries of the listed packages (copies in the artifact store below `artifacts/<project>/<repo>/<arch>/<patchinfo>/`, together with `bininfo.json`, `snapshot.json`, `updateinfo.xml` and `build.log`); a listed package already in the previous snapshot keeps its frozen binaries, a newly listed one takes its current ones. The patchinfo's `bininfo.json` never enters the build repository index (`admin buildrepo rebuild` skips patchinfo units). `bsgo package trigger` forces a rebuild.

The publisher adds the frozen binaries of every succeeded patchinfo to the repository and merges the `updateinfo.xml` of all of them into `repodata/updateinfo.xml` (registered in `repomd.xml`), without the OBS internal fields. The repository state hash covers the updateinfo, so a changed patchinfo republishes. The update follows OBS: `id` is the incident number (or `<project>::<package>` when unnumbered), `from` the packager, `type` the category, `title` the summary, `severity` the rating, `release` the project name with `:`/`_` replaced by spaces ("SUSE SLFO 1.2"), `issued` the build time, references from the issue trackers (`cve` and `bnc` use the SUSE URLs; unknown trackers are dropped).

`list --json` is an array (never null) ordered by name of `{"name","incident","category","rating","summary","packages","tree","error"?,"states":[{"repo","arch","state","details"?}]}`; `--state` keeps the patchinfos that have such a state. `show --json` adds `description`, `issues` and `updateinfo_xml` (empty until the patchinfo succeeded; read from the artifact store with `S3_ENDPOINT`/`S3_BUCKET`, several succeeded repositories or architectures need `--repo` and `--arch`).

---

## 4. Watching a Project (`bsgo watch`)

```bash
bsgo watch <project> [--repo R] [--arch A] [--state S] [--interval 2s]
bsgo watch <project> --once [--state S] [--json]
bsgo watch <project> --history <package> [--limit 20] [--json]
```

The project is required (positional, or `-p/--project`). A missing or unknown project fails with the list of known projects.

**Data.** The current state is read from the PostgreSQL table `package_build_state` (the same source and counts as `bsgo project status`), polled every `--interval`. One row is one package unit (`package[:flavor]`) in one repo and arch with its current or last job. NATS is only used for live build logs (`bsgo.logs.<jobid>`), worker names (heartbeats on `bsgo.workers.heartbeat` carry `active_job_ids`) and to refresh immediately when a `bsgo.status` message arrives. The TUI keeps working, without logs and worker names, if NATS is unreachable.

**Default view.** Packages in state `building`: package[:flavor], repo/arch, state letter and name, elapsed time (`building_seconds`), short job id and worker, longest-building first. The header shows the counts per state, then one summary line per repository and architecture like the right column of `osc results` (`standard x86_64: .120 F1 %2`; the repository state from `prpa_state`, for example `[published]`, is shown in brackets once the backend recorded one). Below the list the worker fleet panel shows every worker with all of its active jobs (package, repo/arch, elapsed time when the job is in the state table). Workers without a heartbeat for 60 s are dropped.

**State letters** follow OBS: `.` succeeded, space disabled (printed `_` in summaries), `U` unresolvable, `F` failed, `B` broken, `b` blocked, `%` building, `f` finished, `s` scheduled, `L` locked, `x` excluded, `d` dispatching, `S` signing, `?` no state or unknown. States are treated as data: a state the backend starts emitting later shows up in counts and summaries (as `?` until it gets a letter) without a code change. `?` in the TUI toggles the legend.

| Key | Action |
|-----|--------|
| `b` `s` `f` `u` `k` | building (default), scheduled, failed, unresolvable, blocked |
| `a` | all states |
| `/` | search by package substring (Enter keeps, Esc clears) |
| Up/Down | select a row |
| Enter, `l` | logs of the selected job (saved log plus live stream; Esc closes) |
| `?` | toggle the state letter legend |
| `m` | architecture matrix (counts per arch and state; not the default) |
| `q` | quit |

**`--once`** prints the snapshot of `--state` (default `building`, `all` for every state) as a plain table and exits. With `--json` it emits one deterministic document on stdout, sorted by package, flavor, repo, arch, with no ANSI:

```json
{"project": "...", "repo": "...", "arch": "...", "state": "building",
 "counts": {"building": 3, "failed": 1},
 "repositories": [{"repo": "standard", "arch": "x86_64", "repo_state": "building", "counts": {"building": 3, "failed": 1}}],
 "packages": [{"package": "glibc", "repo": "standard", "arch": "x86_64", "state": "building",
               "job_id": "...", "updated_at": "...", "building_seconds": 2832}]}
```

`packages[]` uses the entry type of `bsgo project status --json`. Worker names are only resolved in the TUI.

**`--history <package>`** lists earlier jobs of one package, newest first, one entry per job with its latest status (`job_id`, `phase`, `repo`, `arch`, `worker`, `exit_code`, `reason`, `last_update_at`). It reads the `JOB_STATUS` stream backwards, at most 20000 messages, and stops after `--limit` jobs (default 20). `--repo` and `--arch` narrow it.

---

## 5. Prototype Validation & Artifacts

- **Runnable Code**: `prototype/cli/`
- **Execution Test**:
  ```bash
  cd prototype/cli
  go test -v ./...
  ./bsgo project list
  ./bsgo package show openSUSE:Factory/chromium
  ./bsgo build status job-9a8b1c --json
  ```
