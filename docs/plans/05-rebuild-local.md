# Plan: OBS-faithful `rebuild: local`

Status: W1-W4 and W7 implemented; W5, W6, W8 open
Audience: implementation agents (Sonnet) + human reviewer
Depends on: plan 01 (checker), plan 04 (release counters)

Follow AGENTS.md and the rules of plan 01 §0/§6 (quality gates, table-driven
tests with real in-memory types, funlen/gocognit limits, no suppression, plain
logs, CLI with `--help` examples, `--json`, `--dry-run`, `--yes`). OBS is the
reference; deviations are listed in §4.

---

## 1. Problem

`pass.meta()` (`pkg/scheduler/checker/meta.go:64-68`) returns
`newMetaResult([]string{commit + "  " + name})` for policy `local`, and
`decideUnit`/`settleExisting` (`decide.go:177-192, 370-384`) compare that hash
with `package_build_state.built_meta`. All succeeded rows on aisrv carry the
real (transitive) meta, so switching the target to `local` makes every unit a
"meta change": a mass reschedule. OBS under `local` never compares metas; it
compares the srcmd5 of the last build only, and the meta it stores is still the
full meta of the build.

A second defect: jobs scheduled under `local` today store the one-line meta as
`meta`/`built_meta` and as the meta tree that consumers embed. Switching back
to `transitive` then cannot tell what really changed.

Live state on aisrv (SUSE:SLFO:1.2 x86_64, read-only query, 2026-11-28):

| state | built_commit = source_commit | built_meta = meta | rows |
|---|---|---|---|
| succeeded | t | t | 2841 |
| failed | f | f | 328 |
| failed | t | f | 14 |
| unresolvable | f | f | 829 |
| unresolvable | t | f | 1 |
| unresolvable | t | t | 22 |
| excluded | f | f | 251 |

Nothing is scheduled or blocked. The live target `standard` has no `rebuild`
flag and still has the bootstrap dependency `SUSE:SLFO:1.1/standard`.

## 2. OBS behaviour (verified in `~/Devel/open-build-service/src/backend`)

`BSSched/BuildJob/Package.pm` `check()`:

1. 106: `$rebuildmethod = $repo->{'rebuild'} || 'transitive'`.
2. 110-128: `@blocked` = edeps whose source package is not ready (cycle members
   pruned by cyclevel only in phase > 1). Under `local` the blocked verdict is
   postponed (not for cross builds with `conf_host`).
3. 147-173: `lastcheck` = srcmd5 from the first line of `:meta/<pkg>` + md5 of
   the meta; a meta of the form `<srcmd5>  pkg\nfake...` marks a build that
   produced no meta (setup failure, `BuildJob.pm` 570-579).
4. 175-184: blocked under `local`, and the last build has the current srcmd5,
   is not fake and has no relsync trigger → `done`. Otherwise `blocked`.
   The comment says "successful build", but `:meta` is also written for
   **failed** builds (`bs_worker` 5220 "always send the log and the meta
   files"; `BuildJob.pm` jobfinished renames it into `:meta` for failed 626,
   unchanged 606, succeeded 676). `Checker.pm` 1416-1419 converts `done` into
   `failed` or `succeeded` by the presence of `:logfiles.fail/<pkg>`.
5. 186-197: no meta → "new build"; srcmd5 differs → "source change".
6. 198-211: fake meta → `failed` for 4 h, then "retrying bad build".
7. 212-217: `local` (or hasbuildenv) → `goto relsynccheck`. No meta
   comparison, no cyclevel, so no cycle postponement (that is 309-322, only
   on the meta path).
8. 350-358 relsynccheck: `relsynctrigger` (`Checker.pm` 1013-1058: B_CNT of
   the package's current versrel below `relsyncmax` of its `bcntsynctag`;
   packages in `:logfiles.fail` are excluded) → "rebuild counter sync",
   else `done`.

Consequences:

- Under `local` a failed build with the same srcmd5 is **never retried
  automatically**; only a source change, `osc rebuild` (`bs_repserver`
  3347-3352 unlinks `:meta` → "new build"; `--code=failed` selects failed
  packages) or the 4 h fake retry does it.
- Under `transitive` a failed build is retried only when its meta changes.
  bsgo already does this (`settleExisting`: `row.Meta == meta && failed`).
- The meta file is computed by the **worker** from the bdeps it really
  installed (`bs_worker` getbinaries 3074-3138, `gen_meta`, written to
  `.build.meta` at 4076), independent of the rebuild method. So builds made
  under `local` carry their full meta, and switching to `transitive` later
  rebuilds exactly what is stale.
- `BuildJob.pm` 1436-1442 (kiwi/docker/productcompose): under `local` a meta
  difference is `done`. Same outcome as the package path.
- `Checker.pm` 531-536: an scmsync project with `rebuild=local` is `blocked`
  while source updates are running (atomic switch to a new source state).
- `Checker.pm` 738: `block=local` ignores not-ready packages of other prps.

## 3. Design

### 3.1 The meta is always the real meta of the build

`meta()` computes the full meta for every policy; `local` uses the
`transitive` form (`metaPolicy()`: local → transitive, direct → direct,
transitive → transitive). The rebuild policy only decides whether a meta
change triggers a build, like OBS. Consequences:

- Jobs scheduled under `local` store the full meta lines/hash (`meta`,
  `built_meta`, `build_meta` tree). Consumers embed real trees.
- `built_meta` is always "the meta the last successful build was made with",
  so switching `local → transitive` rebuilds exactly the units whose meta
  differs.
- Under `local` the meta is computed **only when a job is scheduled** (and by
  `resendJob` for rows without a meta), never for units that are done.
- The meta cache key uses the effective meta policy.

### 3.2 Decision under `local` (port of check() 106-217, 350-358)

`decideUnit` keeps its order: `keepJob` → expansion error → policy. For
`local` it calls a new `decideLocal(u, pass)` and returns true (never
postponed). Delete the current `localOK` branch.

```
decideLocal(u, pass):
    row    := ps.row(u)
    forced := ps.isForced(u)
    if !forced:
        if st := localBuild(u, row); st != "":
            ps.keepLocal(u, row, st)        // OBS "done", also when blocked
            return
    if blocked := ps.blockedBy(u, pass); len(blocked) > 0:
        ps.setBlocked(u, ps.blockReason(blocked))
        return
    ps.schedule(u, row, ps.meta(u), localExplain(u, row, forced))
```

```
localBuild(u, row):
    row == nil                                          -> ""
    row.State == failed && row.SourceCommit == u.commit -> failed
    row.BuiltCommit == u.commit && row.BuiltMeta != ""  -> succeeded
    otherwise                                           -> ""
```

Failed comes first: a failed rebuild of a source that once succeeded has the
failed build as its last `:meta` in OBS, so it shows failed.

`keepLocal`:

- failed: `ps.out.add(&decision{unit: u, state: failed, details: row.Details})`.
  No meta or commit, no cancel. Not marked not-ready.
- succeeded: `d := ps.setDecision(u, succeeded, "")`, then
  `d.meta, d.commit = row.BuiltMeta, row.BuiltCommit`. **Never the newly
  computed meta**: a succeeded row copies `meta` into `built_meta` (upsert in
  `pkg/storage/postgres/build_state.go`), which would corrupt `built_meta`.
  `setDecision` cancels an in-flight job of another commit (`withdrawJob`).

`localExplain`: forced → "forced rebuild"; `row != nil && (row.BuiltCommit
!= "" || (row.SourceCommit != "" && row.SourceCommit != u.commit))` →
"source change"; else "new build". "meta change" never appears under `local`.

relsync is not implemented in bsgo (plan 04 §8), so relsynccheck reduces to
`done`.

### 3.3 Interactions

- **keepJob:** unchanged.
- **Expansion errors:** unchanged; unresolvable stays unresolvable under local.
  A unit that becomes resolvable again and has a build of its current source is
  done without a job.
- **Blocked units:** with a build of the current source (succeeded or failed)
  → done with that result. Without one → blocked. Forced + blocked → blocked.
- **Cycles:** no postponement under `local`; `markCycleNotReady` unchanged.
- **Flavors:** each flavor its own unit; a source change schedules all flavors.
- **Forced triggers:** forced skips the done check, schedules "forced rebuild"
  with the full meta and a new attempt (new B_CNT).
- **Release counters:** done units allocate nothing.
- **Excluded/disabled:** unchanged.
- **Switching back `local → transitive`:** `settleExisting` compares the real
  `built_meta` with the current meta; only units whose deps changed rebuild.
- **Failed under transitive after switch back:** existing rule keeps working.

## 4. Deviations from OBS

- D1 Meta computed by the scheduler, not the worker (existing).
- D2 No fake meta / 4 h retry of setup failures (follow-up W8b).
- D3 Lost failure memory after unresolvable/blocked → resolvable (one extra build).
- D4 Commit instead of srcmd5.
- D5 No atomic source switch (`Checker.pm` 531): do bulk re-pins while
  transitive, or trigger consumers afterwards (follow-up W8a).
- D6 relsync not implemented.
- D7 `block: local` is a no-op.

## 5. Work packages

### W1. Checker: local decision and full meta — required
`meta.go`: `metaPolicy()`; `meta()` uses it for `metaDeps`, `metaCheck`,
`genLines`; remove the `local` early return; update the doc comment.
`decide.go`: in `decideUnit`, after the `expErr` block,
`if ps.target.Flags.EffectiveRebuild() == "local" { ps.decideLocal(u, pass); return true }`;
delete `localOK`; add `decideLocal`, `localBuild`, `keepLocal`, `localExplain`.
No storage or schema change.

### W2. Tests — required
New `pkg/scheduler/checker/local_test.go` (world harness; add `w.fail(job,
details)` and `w.setRebuild(policy)`):
1. Switch transitive → local: no jobs, `built_meta` unchanged (regression).
2. Source change under local: one job "source change", full meta lines, and
   `built_meta` after finish equals it.
3. Dependency rebuilt under local → no consumer job (adapt
   `TestRebuildPolicyLocalIgnoresDependencyChanges`).
4. Failed same source → stays failed; force → "forced rebuild", B_CNT+1;
   source change → "source change".
5. Blocked matrix (succeeded-of-source, failed-of-source, source change, never
   built, forced+blocked).
6. Switch back after 3 → only app "meta change"; without changes → nothing.
7. Cycle a ↔ b under local: source change of a → only a.
8. Multibuild: source change → all flavors; failed flavor stays failed.
9. Done units do not touch Bcnt/Versrel.
10. In-flight job for current source kept.
Existing suite: transitive behaviour unchanged.

### W3. Importer: `rebuild=` / `block=` from `_meta` — required
`pkg/obsimport/meta.go`: `xmlRepo` gets `Rebuild`/`Block` attrs, `Repository`
gets the fields, `ParseMeta` validates (rebuild `transitive|direct|local`,
block `all|local|never`, empty allowed; error names the repository),
`project()` sets `Flags.Rebuild`/`Flags.Block` (omitted when empty). Tests in
obsimport and `pkg/cli/project_import_git_test.go`.

### W4. CLI `bsgo project target set` — required
`pkg/cli/project_target.go`, pattern of `project_dependency.go`:
```
bsgo project target set <project> --target <t> [--rebuild transitive|direct|local]
    [--block all|local|never] [--dry-run] [--yes] [--json]
```
At least one of `--rebuild`/`--block`; `--yes` required unless `--dry-run`.
JSON: `{project, target, rebuild, block, previous_rebuild, previous_block,
changed, dry_run}`. Help explains local/transitive semantics, resync timing,
examples. Table-driven tests with the memory store.

### W5. Dry-run prediction (throwaway, not committed)
Extend aisrv `/var/tmp/stage2-measure/tool-src/zz_measure.go` with
`Decide(ctx, prpa, rebuild)` running `prepare()` + `decideAll()` with the
policy overridden, never `emitAndStore`; wrap the Store so
`NextBuildCounters` returns fixed values. Gates: (a) local job set ⊆
transitive job set; (b) every unit with `built_commit == commit` predicted
succeeded/failed; (c) no "meta change" under local; (d) idle-state local count
0, any job "new build"/"source change".

### W6. SLFO bootstrap `_meta` — operator
`<repository name="standard" rebuild="local">` on branch `bsgo-bootstrap`.

### W7. Docs — required
Rebuild policies in the guides; plan 01 D4/step 5 note; `package trigger
--help` mentions retrying failed units under local.

### W8. Follow-ups — optional
W8a atomic source switch; W8b setup-failure retry after 4 h.

## 6. Switch procedure on aisrv

Code first, flag second; rollback: flag first, code second.

1. W1-W4 merged; lint, tests, govulncheck, gosec clean.
2. Deploy `bsgo-server` + `bsgo` CLI, restart; target still transitive; first
   pass `0 scheduled` in idle state.
3. Dry-run (W5) x86_64 and i586, both policies; gates pass.
4. Snapshot `package_build_state` to `/var/tmp/pbs-before-local.csv`.
5. `bsgo project target set SUSE:SLFO:1.2 --target standard --rebuild local --dry-run --json`,
   then `--yes`; wait for resync or restart.
6. Expected: succeeded stay, failed stay, unresolvable stay; jobs only new
   builds/source changes/forced; no "meta change".
7. W6.
8. Retry failed units with a `bsgo package trigger` loop (≈342 on x86_64).
9. Monitor.

Rollback: set `--rebuild transitive` (predict with W5 first), then redeploy an
older binary if needed.

## 7. Open question for the user

Plan 01 D4 relies on `rebuild: transitive` to replace binaries built against
SUSE:SLFO:1.1 once the bootstrap path is removed; under `local` removing it
rebuilds nothing. Recommendation: local now; when removing the bootstrap path,
temporarily set transitive, predict with W5, converge, set local again.
