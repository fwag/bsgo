# Plan: Per-architecture dependencies (Bootstrap Dependency per arch)

Status: implemented (W1-W6); W7 pending (operator)
Audience: implementation agents (Sonnet) + human reviewer
Depends on: plan 01 (checker, Bootstrap Dependency D4), plan 05 (rebuild local)

Follow AGENTS.md and plan 01 §0/§6: quality gates (golangci-lint, govulncheck,
gosec), table-driven tests with real in-memory types (memory store, fakeDoD),
funlen/gocognit limits, no suppression, plain logs, CLI with `--help`
examples, `--json`, `--dry-run`, `--yes`. OBS is the reference; deviations are
listed in §4.

## 1. Problem

A target dependency (`targets.<t>.dependencies[]`) applies to every arch of the
target. SUSE:SLFO:1.2 `standard` has `[x86_64, i586]` and one Bootstrap
Dependency `{url: http://127.0.0.1:8088/, type: rpm-md, name:
SUSE:SLFO:1.1/standard}`. x86_64 must stop resolving against SLFO 1.1; i586
builds only glibc and gcc13 (`BuildFlags: !*`, `onlybuild:`) and takes all its
build tools from 1.1, so it must keep it.

## 2. OBS behaviour (verified in ~/Devel/open-build-service/src/backend)

- `BSXML.pm $download`: attributes `arch`, `repotype`, `url`; children
  `archfilter`, `master{url,sslfingerprint}`, `pubkey`, on the repository that
  is the DoD repo.
- `BSVerify.pm` verify_repo: each `download/@arch` must be an arch of the repo,
  at most once.
- Lookup is per scheduler arch: `(grep {$_->{'arch'} eq $myarch}
  @{$repo->{'download'}})[0]` (BSSched/DoD.pm 297/343/376, ProjPacks.pm 1709,
  bs_srcserver 4823/4879/4894). An arch without a download entry gets no DoD
  content.
- Path elements resolve per arch (`project/repo/<arch>`); a path repo without
  content for the arch contributes nothing.
- `archfilter` (bs_dodup parsemetadata) filters package archs while parsing
  metadata; it does not choose scheduler archs. Out of scope.
- `getconfig` layers config per prp, never per arch.

bsgo puts the DoD URL on the consumer's dependency entry, so an `archs` list on
that entry means the same as a DoD repo with `<download>` only for those archs.

## 3. Design

### 3.1 Manifest (pkg/manifest/manifest.go)

```go
type DependencySource struct {
    Project string   `yaml:"project,omitempty"`
    Target  string   `yaml:"target,omitempty"`
    URL     string   `yaml:"url,omitempty"`
    Type    string   `yaml:"type,omitempty"`
    Name    string   `yaml:"name,omitempty"`
    // Archs restricts the entry to these scheduler architectures of the
    // target (OBS <download arch>); empty means every architecture.
    Archs []string `yaml:"archs,omitempty"`
}
func (d DependencySource) AppliesTo(arch string) bool // empty = all
func (d DependencySource) Key() string                // Name, else URL, else project/target
func (prj *ProjectManifest) ValidateDependencies() error
```

- Missing `archs` = all archs; `omitempty` keeps stored YAML byte-identical.
- Allowed on url and project entries (project: bsgo extension, §4).
- Validation (non-empty, unique, each a target arch; url entries need name;
  project entries need project+target) runs where projects are written:
  `project add`, `project apply`, `project dependency set`, `import-obs-git`,
  `convert-obs`. Not in `ParseProject` (postgres loads through it). At runtime
  an `archs` value that is not a target arch never matches.

### 3.2 Path and pool

- `buildconfig.PathElem` gets `Archs []string` (from `PathFromTarget`) and
  `AppliesTo(arch)`. The own element has no Archs.
- Config layering (`Layer`, publisher policy, indexer exports, `parseConfig`)
  keeps the full path. `configHash` unchanged.
- `pass.buildPool` (pool.go): `if !el.AppliesTo(ps.prpa.Arch) { continue }`
  before `pathRepo`; `ps.sources` stays aligned; no DoD call for skipped
  elements.
- `events.go pathHas`: also require `el.AppliesTo(p.Arch)`.
- Pool cache key (arch + blob hashes): x86_64 gets a new pool, i586 unchanged.

### 3.3 DoD (pkg/dod): no change
One rpm-md repo per URL; the 1.1 mirror is a mixed repo; arch selection
happens before the fetch.

### 3.4 Jobs and workers: no change
Bdeps carry an S3 key or absolute URL per binary from the filtered pool.

### 3.5 Metas and hashes
- Dependency entries are never hashed: deploying with no `archs` changes
  nothing.
- After `archs: [i586]` on 1.1, x86_64: units not using 1.1 binaries unchanged;
  units using 1.1 binaries that still resolve get a different meta, ignored
  under rebuild local (no job); units needing a 1.1-only package become
  unresolvable (expErr before decideLocal, like OBS); their binaries stay in
  the build repo.
- A later switch to direct/transitive rebuilds every unit built against 1.1
  binaries (intended convergence, plan 01 D4); predict with the dry-run tool.
- i586 unchanged.

### 3.6 Importer
- `AddBootstrapDependency(prj, url, name string, targets, archs []string)`;
  archs sorted/deduped, validated against each listed target's archs.
- `import-obs-git --bootstrap-archs` (StringSlice, needs `--bootstrap-url`).
- OBS `_meta <download>` not mapped (optional stderr warning).

### 3.7 CLI (pkg/cli/project_dependency.go)
```
bsgo project dependency set <project> --target <t> --name <key>
    (--archs a[,b] | --all-archs) [--dry-run] [--yes] [--json]
```
- `--name` matches `Key()`; exactly one of `--archs`/`--all-archs`; `--yes`
  required unless `--dry-run`; validates the modified clone.
- JSON `{project,target,name,archs,previous_archs,changed,dry_run}`; arrays
  never null (`[]` = all archs).
- Help: OBS `<download arch>` equivalent; config still layered for all archs;
  effect under local vs transitive; picked up at next resync or restart.
- Optional `bsgo project dependency list <project> --target <t> [--json]`.

### 3.8 Docs
`docs/specs/01-manifest-schemas.md` (`dependencies[].archs`),
`docs/specs/03-cli-and-agent-interface.md` (`dependency set`/`list`,
`--bootstrap-archs`), plan 01 D4 note.

## 4. Deviations from OBS
- Arch restriction on the consumer's entry, not on a DoD repository.
- `archs` also on project dependencies.
- Invalid `archs` rejected on write, ignored on load.
- `archfilter`, `master`, `pubkey` not implemented.

## 5. Work items
- W1 manifest (+ tests: byte-identical round trip without archs, validation).
- W2 buildconfig PathElem.Archs/AppliesTo (+ tests; Layer unchanged).
- W3 checker: buildPool filter, arch-aware pathHas (+ harness tests: x86_64
  unresolvable with zero DoD calls, i586 scheduled with boot bdep URL, local
  keeps succeeded units, Dependents respects archs).
- W4 importer `--bootstrap-archs` + ValidateDependencies in add/apply/convert.
- W5 CLI `dependency set` (+ optional `list`), table tests.
- W6 docs.
- W7 (operator) aisrv procedure §6.

## 6. Procedure on aisrv
Code first, data second; rollback data first, code second.
1. W1-W6 merged; gates clean.
2. Deploy bsgo-server and CLI, restart; first passes `0 scheduled`, counts
   unchanged.
3. Predict with the dry-run tool (rebuilt on the deployed commit) using a
   project.yaml with `archs: [i586]` on the 1.1 entry; gates: i586 identical,
   x86_64 local no meta-change jobs, record the new unresolvable list.
4. Snapshot package_build_state.
5. `bsgo project dependency set SUSE:SLFO:1.2 --target standard --name
   SUSE:SLFO:1.1/standard --archs i586 --dry-run --json`, then `--yes`;
   restart bsgo-server.
6. Verify: x86_64 predicted unresolvable set, nothing scheduled; i586
   unchanged; x86_64 jobs carry no 127.0.0.1:8088 bdep URLs.
7. Mirror in the import repo (`--bootstrap-archs i586` on future imports),
   otherwise the next `project apply` drops it.

Rollback: `--all-archs --yes`; redeploy older binary only after removing every
`archs` key (old binary drops unknown keys on upsert).
