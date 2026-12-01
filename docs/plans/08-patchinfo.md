# Plan: OBS-faithful patchinfo builds and updateinfo publishing

Status: test slice implemented for ONE patchinfo (incident 158, open-vm-tools),
deployed and verified on aisrv 2026-12-01 (succeeded, updateinfo in repodata,
`zypper patches` / `zypper info -t patch 158` in a Tumbleweed container); the rest of the plan is still proposed (waiting on the human for
§6). Decided for the slice: D1 (a), D3 (a) frozen binaries, D4 (b) inline in
the checker, D5 (a) `issued` = build time, D9 yes, D10 no numbering. Done:
`pkg/patchinfo` (Parse/Verify, `Check`, `Plan`/snapshot, `Update`/`Render`,
`builder` subpackage = §5.5 without D2 checksums, provenance and failed-build
logs), `pkg/updateinfo` (schema, `ForPublish`), manifest `patchinfo:` block,
`bsgo patchinfo add|list|show` (single directory import instead of the
importer scan §5.3, no `--no-patchinfo`, no `build.enabled` override),
checker unit kind (§5.4: `seperate_build_arch`/local only), publisher
(`PatchinfoEnrichment`, frozen binaries as candidates, state hash covers the
updateinfo), GC metadata files, `v1.Advisory` and the old publisher XML types
removed. Not done: `issue-trackers.yaml` and `--updateinfo-from-overwrite`
(built-in SUSE defaults in `patchinfo.DefaultTrackers`, W0 oracle still
needed), `embargo_date` file, `patchinfo render`, i586/`patchinfo.ga` handling
(D6), bounded parallel builds, spec 02.

Next steps (2026-12-02):
1. Import 5-10 patchinfos of different kinds (security, recommended with
   flavors, `<message>`, `reboot_needed`) with `bsgo patchinfo add`; verify the
   merged `updateinfo.xml` and `zypper lp` with several patches.
2. Test: rebuild when a `_patchinfo` changes, the blocked state, and a real
   `zypper patch` install (container with an older package installed).
3. src.rpm missing from the snapshot and pkglist (OBS includes it): check
   whether bsgo keeps the unit's src.rpm and fix the snapshot.
4. W0 reference data (user, kept outside the repo) to check tracker URLs (CVE
   `.html` form), `from` and the rendered fields; then `issue-trackers.yaml`.
5. D6 `patchinfo.ga` (`locked` state or `build.enabled` override).
6. Before importing all 2066: importer scan (§5.3), bounded parallel builds /
   work queue (D4 a), `embargo_date`, `patchinfo render`, spec 02.
Audience: implementation agents (Sonnet) + human reviewer
Depends on: plan 01 (checker, build repository, publisher), plan 03 (artifact
GC), plan 05 (rebuild local).

Follow AGENTS.md and plan 01 §0/§6: quality gates (golangci-lint, govulncheck,
gosec), table-driven tests with real in-memory types (memory store, MemoryStore
S3, MemoryBlobs), funlen/gocognit limits, no suppression, plain logs, CLI with
`--help` examples, `--json`, `--dry-run`, `--yes`. OBS is the reference;
deviations are listed in §7. Perl/OBS tools are test oracles only.

## 1. Problem

- SUSE:SLFO:1.2 (`~/Devel/packages/SLFO`, branch `bsgo-bootstrap`, on top of
  `slfo-1.2` of https://src.opensuse.org/products/SLFO) has **2066**
  top-level directories `patchinfo.<timestamp>.<id>[.lp]/` and `patchinfo.ga/`,
  each holding one `_patchinfo` file and nothing else. They are plain
  directories, not submodules.
- OBS builds them as packages of the project: `succeeded` per architecture,
  `excluded` ("no package enabled" when every listed package is excluded,
  "package whitelist" on i586), `locked` for `patchinfo.ga`.
- bsgo: `project import-obs-git` builds packages from `.gitmodules` + tree
  gitlinks only (`pkg/obsimport/gitimport.go:257 BuildPackages`); the
  patchinfo directories are silently dropped (OBS lists them as built
  packages in the SUSE:SLFO:1.2 result).
- The published bsgo repository has no `updateinfo.xml`, so `zypper lp` /
  `zypper patch` / `zypper list-patches --cve` see nothing.
- The publisher has an unwired hook: `publisher.EnrichmentSource`
  (`pkg/publisher/publisher.go:85-99`, nobody sets `Enrich`),
  `publisher.enrich` (`subrepo.go:168-189`, standard sub-repo only),
  `EnrichMetadata`/`GenerateUpdateInfoXML` (`modifyrepo.go:119-265`) built on
  `v1.Advisory` (`pkg/proto/v1/messages.go:357-386`). Its XML is not the OBS
  schema: `from="bsgo"`, `version="2.0"`, `status` always stable, no `src`
  attribute, no `message`, no per-package `reboot_suggested` /
  `restart_suggested` / `relogin_suggested`, epoch forced to "0" even when
  absent. It is reusable as a modifyrepo_c wrapper, not as a schema.

## 2. The data (survey of all 2066 `_patchinfo`, bsgo-bootstrap b44aefd4)

| Element | Count | Notes |
|---|---|---|
| `<patchinfo incident="N">` | 2066 | every file numbered, 1..2072, no duplicates |
| `category` | 2066 | security 1350, recommended 697, optional 15, feature 3, no_updateinfo 1 (`patchinfo.ga`) |
| `rating` | 2066 | important 1217, moderate 770, critical 43, low 36 |
| `packager`, `summary`, `description` | 2066 | |
| `seperate_build_arch` | **2066** | every patchinfo builds per arch (the GA one says why in a comment) |
| `package` | 7483 in 2066 files | 1 to 61 per file, `patchinfo.ga` 3943; 4156 distinct names, 683 are multibuild flavors (`apache2:devel`, `ant:junit5`) |
| `issue` | 31636 | trackers cve 16387, bnc 14924, jsc 323, fate 1, ijsc 1; 15911 without title text |
| `reboot_needed` / `zypp_restart_needed` / `message` / `blocked_in_product` | 47 / 11 / 13 / 1 | |
| `releasetarget`, `binary`, `stopped`, `retracted`, `embargo_date`, `relogin_needed`, `name`, `version` | 0 | supported by OBS, unused here |

- Package names not in the project: only `patchinfo.ga` lists three
  (`clamav-database`, `containerized-data-importer`, `kubevirt`, since renamed
  to versioned packages). In OBS it is `locked`, so it is never re-checked.
- Incident numbers are written by the product repository CI, not by OBS:
  `.gitea/workflows/patchinfo_numberator.yaml` runs
  a numbering action on every push and commits
  "Update incident numbers [skip actions]". Example: e9f2c4f7 creates
  `patchinfo.20261103164237474120.dd4ed258cb8b{,.lp}/_patchinfo` with a bare
  `<patchinfo>`, bddd7592 (AutoGits Workflow Bot) adds `incident="2069"` and
  `"2070"`. The action source is not public; "next free number" is inferred
  from the diffs only.
- A patchinfo is created in the same commit as the submodule bumps it
  describes ("Update submodules from pool/X#n and create patchinfo.<ts>.<id>").

## 3. OBS behaviour (verified in ~/Devel/open-build-service @3b4542b7de)

### 3.1 Source and detection
- obs-scm-bridge turns every plain subdirectory of a project git into a package
  with `?subdir=<dir>` (`scm_bridge/project.py:64-120`,
  `obs_scm_bridge:748-772`); the revision is the subdir tree id
  (`get_subdir_info`, `obs_scm_bridge:630-637`).
- A package is a patchinfo when its files contain `_patchinfo`; no other files
  are allowed except `_scmsync.obsinfo` (`bs_srcserver:750-753`).
  `getprojpack` parses it with `$BSXML::patchinfo` and `verify_patchinfo`; a
  parse or verify error becomes `pinfo.error` "bad patchinfo..." (= broken)
  (`bs_srcserver:1728-1743`).
- Schema `BSXML.pm:249-283`: attribute `incident`, `version`; elements
  `package*`, `binary*`, `releasetarget*{project,repository}`,
  `issue*{tracker,id,documented,_content}`, `category`, `rating`, `name`,
  `summary`, `description`, `message`, `swampid`, `packager`, `retracted`,
  `stopped`, `seperate_build_arch`, `blocked_in_product`, `embargo_date`,
  `zypp_restart_needed`, `reboot_needed`, `relogin_needed`.
- `verify_patchinfo` (`BSVerify.pm:110-120`): `name` is a filename; category
  in {security, recommended, optional, feature, ptf, no_updateinfo};
  releasetarget project/repository names valid.

### 3.2 Scheduling (`BSSched/Checker.pm`, `BSSched/BuildJob/Patchinfo.pm`)
- Build type `patchinfo` when `pdata.patchinfo` is set (`Checker.pm:847-848`);
  patchinfos are moved to the end of the package order so they see this pass's
  states of everything else (`Checker.pm:876, 972-977`). Package flags,
  `BuildFlags: onlybuild:` ("package whitelist") and `excludebuild:` apply
  before the build type (that is why i586 is all "package whitelist").
- `check` (`Patchinfo.pm:111-348`), in order:
  1. `seperate_build_arch`: build in every scheduler arch with only that arch
     as source (`:124-129`). Otherwise build only in the first repo arch and
     collect all archs; other archs report `excluded "is built in
     architecture '<a>'"` and maintain `.waiting_for_<arch>` marker files
     (`:167-220, 322-327`).
  2. `releasetarget` given and none matches the repo's release targets ->
     `excluded` (`:136-143`).
  3. `stopped` -> `broken "patchinfo is stopped: <text>"`; no category ->
     `broken "patchinfo lacks category"` (`:145-146`).
  4. ptype: `binary` for project kind `maintenance_incident`, else `local`
     (`:148-149`). SLFO 1.2 has no kind: `local`.
  5. Package list: `<package>` entries, missing ones ->
     `broken "missing packages: a, b"`; no `<package>`: every non-aggregate,
     non-patchinfo package of the project (`:151-165`). Empty ->
     `broken "no packages found"`. The broken check comes before the
     "nothing changed" check (`:222`).
  6. ptype local: `:meta/<patchinfo>` equal to `"<srcmd5>  <packid>"` ->
     `done` ("nothing changed"): a local patchinfo is rebuilt **only when its
     own source changes**, never because a listed package was rebuilt
     (`:224-238`; `%metas = ()` for local, `:330`).
  7. Per arch and listed package (`:255-328`): `excluded` -> skip; a state not
     in {done, failed, succeeded, disabled, locked} -> blocked `"<arch>/<pkg>
     (<code>)"`; last build failed -> blocked `(failed)` unless
     disabled/locked without an earlier success; never built -> blocked
     `(no logfiles.success)` unless disabled/locked (then skipped);
     `enabled_seen` unless disabled; push `<arch>/<pkg>` to `tocopy`.
  8. blocked -> `blocked "<first 10>, ..."` (`:332-337`); no enabled package
     -> `excluded "no package enabled"` (`:340`, the 16 x86_64 excludes, e.g.
     `libnxz`, `libzpc-legacy`); empty tocopy -> `broken "no binaries found"`;
     else `metacheck` -> build (`:342-347`).
- `build` (`Patchinfo.pm:436-790`) runs **inside the scheduler** (no worker):
  - Reuse: `.updateinfodata` of the previous result lists `packages`
    (tocopy), `binaryorigins` (file -> `<arch>/<pkg>`), `firstissued`,
    `filtered`, `supportstatus`, `target` (`:473-481, 768-778`). For ptype
    local a tocopy entry present in the old result **reuses the old copies**
    (`:491-492, 508-521`): the binaries are frozen at the first build; only
    newly listed packages are copied from the current build result.
  - Copy = hardlink of every `.rpm`/`.deb` (+ containers, helm, appdata,
    `*.slsa_provenance.json`) of `<arch>/<pkg>` into the job dir
    (`get_bins :71-102`, `:543-632`); a file name already taken by an earlier
    tocopy is skipped (`%donebins`). `src`/`nosrc` RPMs are included.
  - `<binary>` filter: other binary names are dropped and remembered in
    `filtered` (`:470, 598-603`).
  - Per binary an updateinfo package `{name, epoch||0, version, release,
    arch, src="<arch>/<file>", filename}` plus `embargo_date`,
    `reboot_suggested=True`, `relogin_suggested=True`,
    `restart_suggested=True` (zypp_restart_needed) from the patchinfo
    (`:633-650`); channel `supportstatus`/`superseded_by` (`:651-660`).
  - `category ptf` -> a real build job with obs-ptf.spec (`:357-422, 668`).
  - Update (`:670-758`): `status` = retracted if `<retracted/>` else stable;
    `from` = packager, optionally overwritten by `BSConfig::
    updateinfo_fromoverwrite` (regex on project); `version` = patchinfo
    version or 1; `id` = incident, or `<project>::<package>` with `:` -> `_`
    (middle cut to 100 chars) when unnumbered; a channel target `id_template`
    (`%Y %M %D %N %C`, date of `firstissued`) rewrites it - SLFO 1.2 has no
    channels, so **id = the incident number**, e.g. `158`; `type` =
    category; `title` = summary; `severity` = rating; `description`;
    `message`; `blocked_in_product`; `release` = `<project>` if the repo is
    `standard` else the repo name, `_standard` stripped, `[_:]+` -> space
    ("SUSE SLFO 1.2", a self-declared "FIXME: do not guess"); `issued date`
    = **now** (epoch seconds).
  - References: issue trackers fetched synchronously from the src server
    (`"XXX: this is not an async call"`, `:717-727`; failure ->
    `broken "could not retrieve issue trackers"`). Unknown tracker or empty id
    -> silently dropped; `cve` ids normalised (`id` CVE-..., URL without the
    prefix); href = tracker `show-url` with `@@@`; title = issue text or the
    URL (`:728-752`). Channel target `requires_issue` -> broken without
    references.
  - `pkglist` has one `collection` (no name/short); `patchinforef =
    "<project>/<package>"` (`:753-758`).
  - `no_updateinfo` writes an **empty** `<updates/>` on purpose ("binaries are
    updates only") (`:759-765`).
  - Result: `updateinfo.xml`, `logfile` "update built succeeded <date>", meta
    `"<srcmd5>  <packid>"` (+ `metas` for binary ptype); a broken build empties
    the dir and logs "update built failed <date>\n\n<reason>" -> state
    `failed` (`:779-789`).
  - `fakejobfinished_nouseforbuild` (`BuildJob.pm:754-800`) moves the result
    straight into the package dir: no signing, no event, not in `:full`
    (`BuildResult.pm:569-571`, `BuildRepo.pm:329`).

### 3.3 Publishing
- `prpfinished` (`BSSched/PublishRepo.pm:114-440`) links the files of every
  package dir into `:repo`, packages in `orderpackids` order (alphabetical for
  non-maintenance_release projects, `ProjPacks.pm:1747-1785`);
  `updateinfo.xml` is renamed `<packid>::updateinfo.xml` (`:315`); for any
  other file name **the first package wins** and later ones are recorded as
  conflicts (`:316-320`). So the frozen binaries a patchinfo holds are
  published next to the current ones: the repository keeps every incident's
  versions.
- `bs_publish`: collects every `*:updateinfo.xml` of `:repo`, drops
  `type="_internal"` updates, digests them into the repo state
  (`:2518-2523, 3144`); `createrepo_rpmmd` strips `patchinforef`,
  `blocked_in_product` and per-package `embargo_date`, `supportstatus`,
  `superseded_by`, writes the concatenation (no id merge) as
  `repodata/updateinfo.xml` via modifyrepo, and writes
  `repodata/embargo_date` with the latest embargo (`:746-777`).
- Downstream product builds (product-composer, `ProductCompose.pm:412-420,
  543-590`, `bs_worker:2086-2096`) consume each patchinfo's own
  `updateinfo.xml` with `src` and `patchinforef`; product-composer
  (`createupdateinfoxml.py`) applies `set_updateinfo_id_prefix` and
  `set_updateinfo_from`, drops `_internal`, merges equal ids and enforces
  embargo. The user-visible ids (product prefix + number) are made there, not
  in SLFO.

### 3.4 Maintenance-release numbering (not used by SLFO 1.2)
- `MaintenanceHelper#get_updateinfo_id` (`src/api/app/helpers/
  maintenance_helper.rb:269-299`): default template `%Y-%C`, attribute
  `OBS:MaintenanceIdTemplate`, or channel target `id_template`;
  `MaintenanceIncident#get_updateinfo_id` (`app/models/
  maintenance_incident.rb:70-89`) fills `%C` from `UpdateinfoCounter`
  (`app/models/updateinfo_counter.rb`, row lock per year/month/day) and passes
  `setupdateinfoid` to the binary copy on release. Ids such as
  `SUSE-SLFO-1.2-<year>-<n>` come from this path or from product-composer;
  in SUSE:SLFO:1.2 itself the id is the bare incident number (to confirm with
  the W0 oracle).

### 3.5 Flags without data in SLFO 1.2
`stopped` (broken), `retracted` (`status="retracted"`), `embargo_date`
(per-package attribute, stripped on publish, `repodata/embargo_date`; release
blocking by the `OBS:EmbargoDate` attribute lives in the API request flow,
`app/models/attrib.rb:117-127`), `releasetarget` (excluded unless matching),
`binary` filter, `blocked_in_product` (only product builds read it).

## 4. AGENTS.md §1 scrutiny: legacy patterns and the bsgo replacement

| OBS pattern | Problem | bsgo |
|---|---|---|
| Hardlinks from package dirs into the patchinfo dir on the shared reporoot | shared POSIX storage | server-side S3 `CopyObject` into the patchinfo unit prefix (Garage stores blocks content-addressed, so a copy adds metadata, not data) |
| `build` runs inside the single scheduler process, plus a blocking RPC to the src server for issue trackers | central loop, sync RPC | checker decides, a stateless builder executes under the existing per-unit lock (D4); trackers are static config loaded at start |
| `.waiting_for_<arch>`, `:schedulerstate.dirty`, `:logfiles.success/fail` marker files | filesystem as state machine | `package_build_state` rows (Postgres) + `bsgo.events.repo.changed` |
| MD5 metas, `.updateinfodata` Storable | weak hash, opaque | sha256 / git tree ids, JSON snapshot |
| Publisher reads `*:updateinfo.xml` from the local `:repo` | local disk | publisher lists succeeded patchinfo units in Postgres and reads `updateinfo.xml` from S3 |
| `issued = now`, `release` guessed from names | non-deterministic, guessed | D5; `release` kept (parity) and configurable later |
| Numbers assigned by a CI bot pushing commits | outside bsgo | git stays the ledger (ADR 0006): bsgo never renumbers; a bsgo-native numberator (API commit + Postgres counter like plan 04) is deferred |

No AGENTS.md conflict needs the human beyond D4 and D5.

## 5. Design

### 5.1 Manifest (pkg/manifest)
A patchinfo is a package manifest with a `patchinfo` block and no recipe:
```go
type PackageManifest struct {
    ...
    Patchinfo *Patchinfo `yaml:"patchinfo,omitempty"`
}
type Patchinfo struct {
    // Tree is the git tree id of the patchinfo directory: its source identity
    // (OBS srcmd5, obs-scm-bridge subdir revision). Not the project commit,
    // which changes on every import.
    Tree string `yaml:"tree"`
    // Path is the directory in the project git (Source.Git).
    Path string `yaml:"path"`
    // XML is the verbatim _patchinfo (D1); parsed with pkg/patchinfo.
    XML string `yaml:"xml"`
}
```
`Source.Git` = project repository URL, `Source.Commit` empty, `Build.Enabled`
true. Validation: exactly one of recipe source (commit) or patchinfo.

### 5.2 Deep modules
- `pkg/patchinfo` (pure, no I/O):
  `Parse([]byte) (*Patchinfo, error)` + `Verify` (§3.1 rules, element order of
  BSXML for re-rendering); `Check(CheckInput) Verdict` implementing §3.2 steps
  1-8 for ptype local with `seperate_build_arch` (input: patchinfo, unit set
  of the project, rows of the listed units in this arch, last result source
  tree); `Plan(prev *Snapshot, listed []UnitBinaries) Snapshot` (reuse rule,
  `donebins`, `<binary>` filter); `Update(p, snap, Params) updateinfo.Update`
  (§3.2 update fields; Params: project, repo, trackers, from-overwrite,
  issued).
- `pkg/updateinfo`: the OBS `updateinfo` schema (`BSXML.pm:1666-1731`:
  update attrs from/status/type/version; id, title, severity, release,
  issued, updated, reboot_suggested, references, description, message,
  pkglist/collection/package with attrs name/epoch/version/release/arch/src +
  internal embargo_date/supportstatus/superseded_by and children filename,
  sum, reboot/restart/relogin_suggested; patchinforef, blocked_in_product);
  `Marshal/Unmarshal`; `ForPublish([]Update) ([]Update, embargo string)`
  (strip + drop `_internal`, §3.3). Replaces `UpdateXML*` and
  `GenerateUpdateInfoXML` in pkg/publisher and `v1.Advisory*` (only user);
  `Enrichment.Advisories` becomes `Updates []updateinfo.Update`.

### 5.3 Importer (pkg/obsimport, `project import-obs-git`)
- Scan the top-level tree entries of type `tree`; a directory holding a
  `_patchinfo` blob is a patchinfo package (others stay ignored, as today).
  `git ls-tree <ref>` gives the tree ids, one `git cat-file --batch` reads all
  2066 blobs.
- Parse + Verify; failures go to the report (`Skipped`) **and** still create
  the package with the raw XML so the checker shows `broken "bad patchinfo:
  ..."` like OBS (decided at check time, not import).
- Report: `patchinfos`, `patchinfos_invalid`. `--no-patchinfo` restores the old
  behaviour (rollback switch).
- `_bsgo/packages.yaml` override gains `build.enabled` (D6, used for
  `patchinfo.ga`).

### 5.4 Checker (pkg/scheduler/checker)
- `unitsOf`: after `manifestVerdict` and `packageFlagExclusion` (so
  onlybuild/excludebuild give `excluded "package whitelist"` as on i586), a
  manifest with `Patchinfo` becomes one unit of kind patchinfo; no recipe
  fetch, no pool, no solv expansion, no meta tree.
- Decided after all other units of the pass (OBS order). `Check` gets the
  states decided in this pass. Verdicts map to rows: excluded / broken /
  blocked (with `BlockedReason` listing units, so `bsgo package why` works) /
  done (keep succeeded) / build.
- Done test (local): `row.BuiltCommit == Patchinfo.Tree` and state succeeded
  or failed. Forced trigger (`bsgo package trigger`) builds again with the
  reuse rule.
- Without `seperate_build_arch`, or ptype other than local (project kind),
  or category `ptf`: `broken "<feature> not supported (plan 08)"`. None occur
  in SLFO 1.2.
- A patchinfo never enters the build repository index and never triggers
  consumers.

### 5.5 Builder (server side, no worker)
Input: prpa, unit, tree, listed units. Under the per-unit lock
(`checker_state.go`), idempotent on (prpa, unit, tree, snapshot digest):
1. Read the previous snapshot `artifacts/<prpa>/<patchinfo>/snapshot.json`
   (if any) and, for newly listed units, their current `bininfo.json`
   (`buildrepo.ArtifactPrefix`).
2. `patchinfo.Plan` -> files to keep and files to copy; `CopyObject`
   `<unit prefix><file>` -> `<patchinfo prefix><file>` (D2), sha256 checked
   against bininfo; provenance files copied next to them.
3. Write `bininfo.json` (the snapshot binaries, so GC and tools see a normal
   unit), `snapshot.json` (`{packages, binaryorigins, firstissued,
   filtered, tree}`), `updateinfo.xml` (one update, empty `<updates/>` for
   no_updateinfo), `build.log` ("update built succeeded <RFC 3339>" or
   "update built failed ...\n\n<reason>"); delete copies no longer listed.
4. Row: succeeded/failed, `built_commit = built_meta = tree`, details.
5. Publish `bsgo.events.repo.changed` for the prpa (publisher dirty).
Execution placement: D4.

### 5.6 Publisher
- `candidates`: add the `bininfo.json` binaries of every succeeded patchinfo
  unit of the prpa (D9), Source = patchinfo prefix. Identical sha256 = no
  conflict (the normal case right after a build); `selectBinaries` keeps its
  deterministic last-key-wins rule and conflict report.
- Wire `Enrich` in `cmd/bsgo-server/publishing.go`: list succeeded patchinfo
  units (Postgres), read their `updateinfo.xml`, `updateinfo.ForPublish`,
  order by unit name (OBS `:repo` ls order), inject; write
  `repodata/embargo_date` when set, delete it otherwise.
- Repo state hash = sha256(index hash, sorted `<unit> <updateinfo sha256>`),
  so a patchinfo change republishes and an unchanged one does not (OBS
  `updateinfos_state`).

### 5.7 GC (pkg/gc)
Patchinfo unit dirs are live (known package) and their `bininfo.json` lists
the snapshot, so `currentBuild` already keeps them; add `updateinfo.xml` and
`snapshot.json` to `metadataFiles` and a test. A removed patchinfo package
loses its dir after the grace period.

### 5.8 Issue trackers and instance config
`config/issue-trackers.yaml` (server flag `--issue-trackers`):
`{name, kind, show_url}` entries; built-in defaults = OBS seeds
(`src/api/db/seeds.rb`: cve `https://www.cve.org/CVERecord?id=@@@`, bnc
`https://bugzilla.opensuse.org/show_bug.cgi?id=@@@`, fate ...); the SUSE
values (bnc on bugzilla.suse.com, jsc, ijsc) come from the W0 oracle.
`--updateinfo-from-overwrite 'regex=value'` mirrors
`BSConfig::updateinfo_fromoverwrite`. Unknown tracker: dropped like OBS, and
one line in `build.log`.

### 5.9 CLI (pkg/cli)
```
bsgo patchinfo list <project> [--repo r] [--arch a] [--state s] [--json]
bsgo patchinfo show <project>/<patchinfo> [--repo r] [--arch a] [--json]
    # parsed patchinfo, row, snapshot binaries, rendered update
bsgo patchinfo render <project>/<repo>/<arch> [--json]
    # the updateinfo.xml the publisher would inject (read-only, for diffs)
```
Content changes are git commits + `project apply` (GitOps, ADR 0006);
rebuild is `bsgo package trigger <project>/<patchinfo> [--dry-run]`. JSON:
arrays never null, deterministic order, no ANSI.

### 5.10 Specs
`docs/specs/01-manifest-schemas.md` (patchinfo block, override
`build.enabled`), `03-cli-and-agent-interface.md` (patchinfo commands),
`02-nats-message-contracts.md` (only if D4 = queue), parity report.

## 6. Decisions needing the human

- **D1 Patchinfo content in the manifest.** (a) verbatim XML in the package
  YAML + tree id (recommended: no fetch in the checker, diffable, the tree id
  is the Merkle identity); (b) only path + tree id, fetch at check time.
- **D2 Snapshot storage.** (a) `CopyObject` into the patchinfo prefix
  (recommended: OBS hardlink semantics, immutable even if a unit rewrites the
  same file name, GC unchanged); (b) references to the unit keys + GC roots
  (no copies, but a rebuild that keeps a file name breaks the snapshot).
- **D3 Frozen binaries (OBS local reuse rule).** (a) faithful: first build
  freezes, later builds reuse (recommended); (b) always take current
  binaries. Either way bsgo never built the historical incident versions:
  after the first import every patchinfo freezes today's binaries, so the
  `version/release` in `pkglist` differ from OBS for packages updated by
  several incidents (§7).
- **D4 Where the builder runs.** (a) JetStream work queue
  `bsgo.patchinfo.pending` (stream PATCHINFO_REQUESTS, durable consumer shared
  by bsgo-server replicas, like the signing stage) - recommended: the first
  pass has ~2065 builds with S3 copies and must not stretch the checker pass;
  (b) inline in the checker write phase behind a `PatchinfoBuilder` interface
  with bounded concurrency (less code, OBS-like, acceptable for the
  hackweek).
- **D5 `issued` date.** (a) OBS: time of the build (recommended for parity of
  meaning only); (b) committer time of the last commit touching `_patchinfo`
  (deterministic, survives rebuilds, closer to the date OBS shows for old
  incidents; one `git log` per directory in the importer).
- **D6 `patchinfo.ga`** (OBS `locked`, would be broken "missing packages" in
  bsgo). (a) `_bsgo/packages.yaml` `build.enabled: false` -> `disabled`
  (recommended); (b) a new `locked` state.
- **D7 Issue tracker URLs**: take the reference instance's `/issue_trackers`
  (W0) as the default for this project, or use the openSUSE seeds.
- **D8 `from`**: packager (OBS default) unless W0 shows a from-overwrite on
  the reference instance.
- **D9 Publish patchinfo-held binaries** (OBS: yes). Recommended yes; no
  visible effect until a listed unit is rebuilt.
- **D10 Numbering**: bsgo reads `incident` from git and never assigns one;
  unnumbered patchinfos get the OBS fallback id. Confirm; a bsgo numberator
  is deferred.

## 7. Deviations from OBS
- Historical incident binaries do not exist in bsgo: snapshots hold the
  binaries current at the first bsgo build (D3).
- Last success / last failure are not separate files: "failed" and "disabled
  with an older success" are judged from the row and the index (a disabled
  unit with binaries in the index is copied, without binaries skipped).
- Only `seperate_build_arch` + ptype local are built; cross-arch collection,
  ptype binary (maintenance incidents), `ptf`, channels (`.channelinfo`,
  supportstatus, `id_template`, `requires_issue`) are `broken "... not
  supported"`.
- Source packages: copied and listed in `pkglist` like OBS, but bsgo does not
  publish a source sub-repository, so their `src` paths do not resolve (zypper
  ignores src entries).
- Conflicting file names: OBS first package wins, bsgo keeps its
  deterministic last-key-wins rule and reports the conflict.
- `issued` per D5; `patchinfo.ga` `disabled` instead of `locked` (D6).
- No container/helm/appdata copies: bsgo workers produce none of them for
  the SLFO units today.

## 8. Scope
Hackweek minimum: W0-W8 with D4(b) allowed: import, checker states equal to
OBS for the shared patchinfos, per-prpa `updateinfo.xml` with correct package
references for every incident, `zypper lp` working.
Deferred: maintenance release workflow and `UpdateinfoCounter` ids,
maintenance_incident projects (ptype binary), channels, ptf, cross-arch
collection, embargo enforcement in a release flow, product-composer consumption
(per-patchinfo `updateinfo.xml` is already in OBS format for it),
bsgo-native numbering, deltarpm/`updated` element.

## 9. Work items (each sized for one Sonnet agent)
- **W0 (user, before W5)** reference data from the OBS instance that builds
  the project, kept outside the repository: `/issue_trackers` and a few
  per-patchinfo `updateinfo.xml` (one security, one with `<message>`, one with
  `reboot_needed`, one with `blocked_in_product`, one recommended with
  flavors).
- **W1 (S)** `pkg/patchinfo` Parse/Verify + `testdata` with 6 real files
  (GA, livepatch, message, blocked_in_product, many issues, minimal);
  round-trip and error table tests.
- **W2 (M)** `pkg/updateinfo` schema, Marshal/Unmarshal, `ForPublish`;
  `patchinfo.Update` (§3.2 fields, cve normalisation, title fallback, id
  fallback with 100-char cut, release guess, no_updateinfo); replace the
  publisher's XML types and `v1.Advisory`; golden tests against W0 files
  (ignoring `issued` and package versions).
- **W3 (M)** manifest `Patchinfo` + validation; importer scan
  (`ls-tree` + `cat-file --batch`), report fields, `--no-patchinfo`, override
  `build.enabled`; tests on a fixture repo with a submodule, a patchinfo, a
  bad patchinfo, a plain dir.
- **W4 (M/L)** checker: patchinfo unit, `patchinfo.Check` (§3.2 steps 1-8,
  table-tested per step), ordering after other units, blocked reasons, done
  rule, forced trigger; harness tests: blocked by a building unit, failed
  unit, excluded-only -> "no package enabled", whitelist on i586, missing
  flavor -> broken, unchanged tree -> no build.
- **W5 (L)** builder per D4: `patchinfo.Plan` reuse/copy, S3 copies with
  sha256 check, bininfo/snapshot/updateinfo/build.log, row, repo-changed
  event; idempotency and crash-in-the-middle tests with MemoryStore.
- **W6 (M)** publisher: patchinfo candidates, `Enrich` wiring, embargo file,
  state hash; tests: updateinfo present, unchanged patchinfo -> no republish,
  old frozen binary published next to a newer unit build.
- **W7 (S)** GC metadata files + test that a snapshot survives a unit
  rebuild.
- **W8 (M)** CLI list/show/render, issue tracker / from-overwrite flags;
  table tests incl. `--json` determinism.
- **W9 (S)** specs 01/02/03, parity report section.
- **W10 (operator)** §10.

## 10. Test procedure on aisrv
Code first, data second; rollback data first.
1. W1-W9 merged, gates clean; deploy bsgo-server and CLI, restart: first
   passes `0 scheduled`, counts unchanged (patchinfo code inert without
   patchinfo packages).
2. Import with `~/bin/slfo-import.sh` into `/tmp/SLFO-1.2-import-test`
   (`patchinfo.ga` disabled in `_bsgo/packages.yaml`, D6); report shows 2066
   patchinfos, 0 invalid; `bsgo project apply --dry-run --json`: +2066
   packages, no other package changed.
3. Snapshot `package_build_state`; DB backup
   `~/bsgodb-before-patchinfo-<date>.dump`.
4. Apply. Gates: no normal unit scheduled (rebuild local); x86_64 patchinfo
   rows end as succeeded / excluded ("no package enabled") / disabled (ga),
   the excluded set equals OBS's for the shared names; i586 all `excluded
   "package whitelist"`; any `blocked`/`broken` explained (`bsgo package
   why`).
5. `bsgo patchinfo show SUSE:SLFO:1.2/<158 patchinfo> --arch x86_64 --json`:
   snapshot = current open-vm-tools binaries; references CVE-2025-41244 +
   two bnc.
6. Published repo: `repomd.xml` has `updateinfo`; in a podman container
   (`podman run --rm -it opensuse/tumbleweed`), add the repo,
   `zypper lp -a`, `zypper info -t patch 158`, `zypper lp --cve
   CVE-2025-41244`; update count = succeeded patchinfos minus no_updateinfo.
7. Oracle diff: `bsgo patchinfo render SUSE:SLFO:1.2/standard/x86_64`
   vs W0 files, normalised (sort, ignore `issued`, package version/release):
   ids, from, status, type, severity, release, title, description, message,
   references, package name/arch sets must match.
8. Idempotency: second pass builds nothing; publisher does not republish.
   Temp branch changes one `_patchinfo` (e.g. rating) -> only that patchinfo
   rebuilds, snapshot reused; trigger a listed unit -> patchinfo stays,
   publisher shows both versions.
9. `bsgo admin gc --dry-run --json`: no patchinfo copies planned for
   deletion.
Rollback: re-import with `--no-patchinfo` + `project apply` (packages,
rows and copies go; GC removes the prefixes after grace), then older binary.

## 11. Risks
- S3 volume/time of the first round (2065 builds, ~7500 unit snapshots;
  Garage dedups data, metadata ops remain) - D4(a) keeps it off the checker.
- Tracker URLs and `from` may differ from the reference instance without W0.
- `pkglist` versions cannot match OBS (D3); zypper sees many patches pointing
  at the same current binaries (harmless: they are installed or applicable
  together).
- Package names with dots and 50+ chars in every CLI/path validator.
- updateinfo.xml for ~2000 updates (~10-20 MB uncompressed) per publish;
  modifyrepo_c time.
- The 2069/2070 livepatch patchinfos list units that fail in bsgo
  (maintenance-only kernels): they stay `blocked`, as OBS would if it
  re-checked them.

## 12. Evidence index
OBS backend: `BSSched/BuildJob/Patchinfo.pm` 71-102, 111-348, 357-422,
436-790; `BSSched/Checker.pm` 847-848, 876, 972-977; `BSSched/BuildJob.pm`
754-800; `BSSched/BuildResult.pm` 569-571; `BSSched/BuildRepo.pm` 329;
`BSSched/PublishRepo.pm` 114-440 (315-320); `BSSched/ProjPacks.pm` 1747-1785;
`bs_publish` 746-777, 2518-2523, 3144, 3357-3366; `bs_srcserver` 750-753,
1728-1743; `BSVerify.pm` 110-120; `BSXML.pm` 249-283, 1666-1731;
`BSSched/BuildJob/ProductCompose.pm` 412-420, 543-590; `bs_worker` 2086-2096.
OBS API: `app/helpers/maintenance_helper.rb` 269-299,
`app/models/maintenance_incident.rb` 70-89, `app/models/updateinfo_counter.rb`,
`app/models/attrib.rb` 117-127, `db/seeds.rb` 205-210, 277-283.
obs-scm-bridge: `scm_bridge/project.py` 64-120, `obs_scm_bridge` 630-637,
748-772. product-composer (github openSUSE/product-composer 57ec22c):
`src/productcomposer/createartifacts/createupdateinfoxml.py`.
SLFO: `.gitea/workflows/patchinfo_numberator.yaml`, commits e9f2c4f7,
bddd7592. bsgo: `pkg/obsimport/gitimport.go:257`, `pkg/publisher/publisher.go:85-99`,
`subrepo.go:168-189`, `modifyrepo.go:59-265`, `pkg/proto/v1/messages.go:357-386`,
`pkg/scheduler/checker/units.go:80-90`, `pkg/gc/artifacts.go:29-34, 251-379`.
