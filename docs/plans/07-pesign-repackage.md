# Plan: pesign / rsasign signing and repackaging (kernel modules, EFI binaries)

Status: approved for the hackweek minimum (2026-12-01)
Audience: implementation agents (Sonnet) + human reviewer
Depends on: plan 02 (bsgo-signd, pkg/signer, pkg/signing, RAWSIGN, DSSE
provenance), plan 03 (artifact GC), plan 05 (rebuild local on aisrv).

Follow plan 01 §0/§6 and AGENTS.md (gates, no MD5, OBS as reference, Perl/obs
tools only as test oracles).

## 1. Problem (aisrv, 2026-12-01)

SUSE:SLFO:1.2 kernel-default built by bsgo ships uncompressed, project-unsigned
modules (sch_hhf.ko 691 KB vs sch_hhf.ko.zst 8.6 KB officially); supermin's
%check runs out of space. Build log: `brp-99-pesign: No buildservice signing
certificate`, `Creating kernel-default.cpio.rsasign`. bsgo has no rsasign,
follow-up build or `_projectcert.crt` handling.

## 2. How OBS does it (source-verified)

### 2.1 Phase 1: normal build (obs-build + pesign-obs-integration)
- Worker supplies the project certificate: bs_worker:4036-4061 — if the recipe
  has `# needssslcertforbuild` (or `Obs: needssslcertforbuild`), getsslcert()
  (bs_worker:1264-1278) writes `%_sourcedir/_projectcert.crt`.
- The cert (bs_srcserver:6345-6386, BSSrcServer/Signkey.pm:83-113) is an X.509
  generated from the project's OpenPGP RSA key by `sign -C` (with key
  inheritance), cached as project meta `_sslcert`, regenerated on key
  create/extend; projects without key get the instance default key's cert.
- P0.1 `sign -C` format (obs-sign sign.c createcert l.1260-1430, x509.c
  x509_tbscert l.500, x509_extensions l.480; verified in source): X.509 v3;
  serial = 20 random bytes (first byte `&0x3f|0x40`, positive); signature
  algorithm sha256WithRSAEncryption (params NULL); issuer == subject, as two
  RDNs in one Name: `CN` (UTF8String) then `emailAddress` (IA5String, UTF8String
  if non-ASCII), each a single-attribute SET; CN/email are the user ID split
  at the last `<` (trailing blanks of the CN removed), so CN is
  `<project> OBS Project` (+ ` (flavor)`), email `<project>@<obsname>`; CN limited
  to 64 and email to 128 bytes (longer ones cut so they end in `...`);
  validity notBefore = min(creation time of the user ID self-signature, now),
  notAfter = key creation + key lifetime (key without expiry is refused);
  UTCTime for 1950-2049 else GeneralizedTime; SPKI rsaEncryption; extensions
  in this order: basicConstraints (critical, CA:FALSE, empty SEQUENCE),
  subjectKeyIdentifier = SHA-1 of the RSAPublicKey DER, authorityKeyIdentifier
  keyid = same (bsgo uses the leftmost 160 bits of SHA-256 instead, RFC 7093,
  because gosec rejects SHA-1 without a suppression), keyUsage (critical, bits 0 and 5: digitalSignature +
  keyCertSign, `03 02 02 84`), extendedKeyUsage (non-critical, codeSigning
  1.3.6.1.5.5.7.3.3); signature BIT STRING, RSA signature zero-padded to a
  multiple of 16 bytes. bsgo deviation (D2): the serial is derived from the
  OpenPGP fingerprint instead of random, so the cert is deterministic and
  `_sslcert` caching is unnecessary. bsgo emits the same DER layout
  (hand-built, not x509.CreateCertificate, which orders extensions
  differently). The `sign` binary is not available as an oracle; openssl and
  Go x509.ParseCertificate are the test oracles.
- Kernel spec (pool/kernel-source@cbbef8d7, kernel-kvmsmall.spec): l.17
  `# needssslcertforbuild`, l.24 `%define compress_modules zstd`, l.74
  BuildRequires pesign-obs-integration; l.159-175 certs from `%_sourcedir/*.crt`;
  l.1302-1331 CONFIG_MODULE_SIG_KEY from the cert (else a throwaway key);
  l.1518-1551 BRP_PESIGN_FILES = image + *.ko, BRP_PESIGN_COMPRESS_MODULE=zstd;
  l.1556-1565 cert shipped in /etc/uefi/certs/. No other module compression.
- brp-99-pesign: cert `$RPM_SOURCE_DIR/_projectcert.crt` (else "No buildservice
  signing certificate", /dev/null); copies every matching file into
  `%_topdir/OTHER/<name>.cpio.rsasign` (newc, full contents; PE images: pesign
  -E signed attributes); writes OTHER/pesign-repackage.spec (cert embedded,
  --compress zstd), pesign-repackage.changes, *rpmlintrc, optional
  pesign-spec-macros and source_files.cpio.
- P0.2 (pesign-obs-integration 10.2+git20250219.c99462c + 3 bsc#1248618
  patches, SLFO 1.2 source pool/pesign-obs-integration@d7d0366; the 1.1 RPM on
  aisrv is older, 10.2+git20240723): confirmed as above. Corrections: the
  rsasign cpio is built with `find . -type f | cpio -H newc -o` from a staging
  directory, so entry names are `<path-in-buildroot>` (GNU cpio 2.15 drops the
  leading `./` that `find .` prints; older ones keep it, readers must accept both;
  the `.sig` cpio uses `<entry>.sig`); 1.2 adds BRP_PESIGN_PACKAGES / `--packages` (substring
  filter of RPM file names to repack, others are copied to OTHER) and an
  early "No repackage RPMs found, exiting" path; the `.sig` handlers in
  the repackage spec are `*.ko.sig|*.mod.sig` (kernel-sign-file pkcs7),
  `*.auth.sig`, `/boot/*`/`*.efi.sig`/vmlinuz/Image/zImage (pesign -I sattrs
  -R, which needs the `-E` signed attributes stored as the rsasign entry
  itself; checked with `pesign -h` hash equality), `*stage3.bin.sig`,
  `*grub.elf.sig` (needs BRP_PESIGN_GRUB_RESERVATION); before applying, each
  `.sig` is checked with `openssl rsautl -verify` against the public key of
  the cert, i.e. the cert MUST carry the same RSA key as the signing key.
  The OTHER copy exclusion regex also excludes `*rpmlintrc`, so rpmlintrc is
  not forwarded. Without `_projectcert.crt` the spec falls back to
  /usr/lib/rpm/pesign/pesign-cert.x509 (a test cert: signatures would not
  verify, so a missing cert must fail the follow-up, not be tolerated).
  pesign-gen-repackage-spec 1.2 only adds %caps, filename quoting and the
  BuildRoot symlink; compression logic unchanged.

### 2.2 Signer: rsasign mode
- bs_repserver:2583-2591: job with RPMs goes to signing when $BSConfig::sign.
- bs_signer signjob: l.909 `*.rsasign` signable; l.969-982 if rsasign exists and
  the job dir has a .spec/.dsc, the follow-up file is the first such file by
  name (pesign-repackage.spec); then ONLY rsasign files are signed (no RPMs, no
  provenance).
- Key (l.922-944): getsignkey(projid) — the project RPM key (inheritance) or the
  instance default key.
- signrsa (l.420-457, 1031-1033): `sign -O -h sha256 --bulk-cpio X.cpio.rsasign`
  = per regular cpio entry a raw RSA PKCS#1 v1.5 signature over sha256(content),
  stored as `<entry>.sig` in a new newc cpio `X.cpio.rsasign.sig`.
- Re-queue (l.1186-1196): job XML gets followupfile, followupsteps++, readytime
  reset, :status deleted; the same job goes back to the dispatcher; no finished
  event. Loop guard $max_followupsteps = 3 (l.66, 1006-1009).

### 2.3 Phase 2: follow-up build (same job, same buildinfo)
- Inputs (bs_worker:4007-4022, getfollowupsources 1188-1194): all job dir files
  (phase-1 RPMs, OTHER files, .sig, logfile, ...); `_projectcert.crt` written
  again (l.4010); same bdeps; file = followupfile; same --release, --disturl,
  --buildflavor (l.4255-4279).
- pesign-repackage.spec.in: unpacks RPMs, applies signatures (kernel-sign-file
  -i pkcs7 -s for .ko, pesign -I sattrs -R for PE), copies debuginfo/debugsource
  and -32bit RPMs and "other" files to OTHER (excluding rpm/spec/changes/
  rsasign/sig/crt/rpmlintrc/_buildenv/_statistics/logfile/meta/
  pesign-spec-macros/source_files.cpio), runs `pesign-gen-repackage-spec
  --compress zstd` and `rpmbuild -bb`. Only place modules are compressed
  (pesign-gen-repackage-spec l.479-573).
- Phase-1 logfile prepended (bs_worker:4987-5003); SLSA provenance reuses the
  phase-1 statement (bs_worker:5136-5138).
- The new upload goes to signing again: no rsasign → normal RPM signing,
  provenance signed last with fixed subjects.

### 2.4 Projects without a key
OBS with a signer is never unsigned (instance default key). OBS without
$BSConfig::sign integrates as built (uncompressed) = bsgo today. No
"compress without signing" path.

## 3. Current bsgo state
| Concern | bsgo today |
|---|---|
| _projectcert.crt | Not provided; no needssslcertforbuild scan; no X.509 from keys (signd has OpenPGP + RAWSIGN only). |
| Phase-1 results | pkg/worker/collect.go:20-30 collects RPMS/*/*.rpm and some OTHER image types; rsasign/spec dropped. |
| Signing | pkg/signing/stage.go:Sign signs RPMs + provenance; no rsasign mode/follow-up. |
| Job states | jobstatus.go succeeded (l.275) → signing; HandleSigned (l.326) → finished; no re-queue. |
| Original BuildJob | only in the JOBS_PENDING message (cmd/bsgo-server/jobsink.go), gone after ack. |
| Raw signatures | signd RAWSIGN + signer.SignRaw = `sign -O -h sha256` output. |
| pkg/signd/efi/authenticode.go | unused fake; deleted in P8. |

Artifact prefix artifacts/<p>/<r>/<a>/<unit>/ is per unit; phase-1 and
follow-up RPM names are identical.

## 4. Decisions (approved)
- D1 Execution model: OBS model — follow-up run of the same job ID on a normal
  worker (no signing credentials on build hosts; no untrusted spec on the
  signer host).
- D2 Certificate: derived from the project key in bsgo-signd (new CERT
  command), matching `sign -C` (format in §2.1, P0.1): self-signed X.509 v3
  SHA256WithRSA, subject = issuer from the key's user ID, serial = the 20 byte
  OpenPGP fingerprint with the top bits masked like sign.c (stable across
  extend), validity = self-signature creation (clamped to now) .. key expiry,
  extensions as `sign -C`. Deterministic generation replaces the `_sslcert`
  cache; `pkg/signer` still caches by fingerprint+expiry.
- D3 Signing-oracle mitigation: **deny-list + allow-list** (user decision
  2026-12-01).
  - Deny-list in the rsasign signer: refuse entries whose content starts with
    `DSSEv1 `, or ends with an OpenPGP hash trailer (0x04 0xFF + be32 length,
    plus v5/v6 trailer forms), and non-regular cpio entries.
  - Allow-list: rsasign is only honoured for units whose source package is in
    a per-project allow-list (project config / bsgo-server flag
    `--rsasign-allow <project>=<glob,...>`; default for SUSE:SLFO:1.2:
    kernel-*, *-kmp-*, grub2, shim, fwupd-efi; exact mechanism chosen by the
    implementer, documented, CLI-inspectable). Not allowed → behave as D7
    (integrate as built, Details "rsasign: not allowed for <pkg>").
  - Implemented (P2/P3): `pkg/signing/rsasign.go` (`SignCPIO`, deny-list:
    DSSE magic, OpenPGP v4/v5/v6 trailer with plausible length, non-regular
    entries, hard links, unsafe names; v3 OpenPGP signatures have no marker
    and cannot be denied, which is why the allow-list exists) and
    `pkg/signing/allowlist.go` (`AllowList`). Mechanism of the allow-list:
    server operator configuration, not project data, so that whoever edits a
    project cannot grant itself signatures of the project key. Rules
    `<project pattern>=<pkg glob>[,<pkg glob>...]` (path.Match syntax; package
    globs match the source package and the full unit name), given by
    `bsgo-server --rsasign-allow` (repeatable) / `BSGO_RSASIGN_ALLOW` (`;`
    separated). A rule replaces the built-in rule of the same project pattern,
    an empty rule (`SUSE:SLFO:1.2=`) disables the pattern; no rule = no rsasign
    (zero value allows nothing). The same `*AllowList` is consulted twice: by
    jobstatus when it decides between rsasign and D7 (P7), and by the signing
    stage (defense in depth, permanent failure `rsasign: not allowed for ...`).
    `AllowList.Entries()` returns the effective rules (`project`, `packages`,
    `source` = default|config) as JSON-tagged structs for the CLI (P8).
- D4 Phase-1 staging prefix: when phase-1 results contain *.rsasign, upload
  all results below `<unit-prefix>followup-<jobid>/`; the follow-up writes the
  final results to `<unit-prefix>`. GC removes the staging dir after grace
  (check G2 recursion).
- D5 Original BuildJob: worker uploads `_buildjob.json` into the staging prefix
  (only for rsasign results).
- D6 Feature flag `bsgo-server --sign-followup` / BSGO_SIGN_FOLLOWUP, default
  false; controls the cert in BuildInfo AND the follow-up path together.
- D7 Project without key / signing disabled / not allowed: integrate phase-1
  as built + Details; no compression-only path.
- Implementation decisions of P5-P8 (2026-12-01, not answered by the plan):
  - D8 The worker keeps all of OTHER and `OTHER/*.rpm` only for jobs with
    `BuildInfo.SSLCert` (set by the server only with `--sign-followup` and for
    projects with a key), so flag off leaves worker results byte-identical. The
    cert is written only for recipes with the marker; in the follow-up it is
    written for every follow-up (bs_worker getsslcert), the signed copy among
    the inputs wins.
  - D9 Reserved result names (`bininfo.json`, `_slsa_provenance.json`,
    `build.log`, `_statistics`, `_buildjob.json`, `_projectcert.crt`,
    `_generated_buildreqs`) are never taken from OTHER: an untrusted build must
    not overwrite the worker's own files (provenance forgery).
  - D10 Follow-up inputs are computed by the server from the signed answer's
    artifact list (all but `bininfo.json`, `_slsa_provenance.json`, `build.log`,
    `_statistics`, `_buildjob.json`); the worker accepts only inputs below
    `<unit prefix>followup-<job id>/`, plain file names, sha256 and size checked.
  - D11 State handling: the unit lock is held while the follow-up is enqueued;
    the dispatcher gets the job before the row says `scheduled`. A follow-up
    that is aborted or lost returns to `scheduled` and the checker re-emits the
    first phase (a full redo, same as a lost phase 1). A server restart while
    signing loses the follow-up the same way (risk in §8).
  - D12 Step counting: phase 1 has no step; a follow-up reports
    `followup_step = N`; a result with rsasign at `followup_step >= 3` fails
    "maximum followup steps reached". The follow-up worker does not collect
    `*.cpio.rsasign`, so in practice the limit is a guard.
  - D13 Allow-list introspection: no server endpoint (the list is operator
    configuration and the HTTP gateway is unauthenticated);
    `bsgo admin rsasign-allow` computes it with the same code from the process
    environment (spec 03 §3.7). CLI `project signkey sslcert` talks to
    bsgo-signd directly and never creates keys.
  - D14 Follow-up log: not concatenated (hackweek minimum); the first-phase log
    stays in the staging directory until GC.
  - D15 `jobSink` gets the certificate (signer `Enabled` + `SSLCert`) instead of
    `jobFromSpec`, which stays a pure function; a signd failure fails the
    emission (the checker retries).

## 5. Target flow
```
checker -> jobSink: BuildJob (+BuildInfo.SSLCert when --sign-followup && signer.Enabled)
worker phase 1: writes sources/_projectcert.crt iff recipe has needssslcertforbuild
                collects RPMs + all OTHER files; rsasign present ->
                upload to <unit>/followup-<jobid>/ (+_buildjob.json); SUCCEEDED
jobstatus.succeeded: FollowupFile(arts) ok && allowed -> signing, Job{Mode:"rsasign", Followup:{File, Step}}
signing stage (rsasign): RAWSIGN each cpio entry (deny-list) -> X.cpio.rsasign.sig,
                upload .sig + _projectcert.crt next to inputs; answer job-signed{Followup}
jobstatus.HandleSigned: Followup -> state scheduled, Details "followup 1/3: pesign-repackage.spec";
                Followups.Enqueue: read _buildjob.json, set BuildJob.Followup{File, Step, Inputs},
                publish JOBS_PENDING (MsgID <jobid>#followup<step>), disp.EnqueueJob
worker follow-up: download Inputs (sha256-checked) into sources (OBS names, no bsgo metadata),
                same bdeps/config/args, recipe = Followup.File; collect RPMS + OTHER/*.rpm;
                provenance = phase-1 statement, subjects = new outputs, internalParameters.followup;
                SUCCEEDED{followup_step}
jobstatus.succeeded: no rsasign -> signing (rpm) -> finished -> integrate -> succeeded
                rsasign again && step >= 3 -> failed "maximum followup steps reached"
```

## 6. Work items
- P0 spikes: (1) cert format from obs-sign `sign -C` source (github
  openSUSE/obs-sign, public) and/or a real OBS project cert; (2) extract
  brp-99-pesign / pesign-repackage.spec.in / pesign-gen-repackage-spec from the
  SLFO 1.2 pesign-obs-integration binary on aisrv and diff against §2; (3)
  what kernel-kvmsmall leaves in OTHER.
  P0 results (2026-12-01, done): (1) and (2) are folded into §2.1 above.
  (3) kernel-kvmsmall 6.12.0-160000.25 (job 8ec918bd on aisrv, 4000 s in the
  KVM worker) leaves in `%_topdir/OTHER`: `kernel-kvmsmall.cpio.rsasign`
  (3167181 512-byte blocks = about 1.6 GB, full file contents: image + all
  *.ko), `pesign-repackage.spec`, `pesign-repackage.changes`, `make-stderr.log`
  (written by the kernel spec itself) and `kernel-source.rpmlintrc`; no
  pesign-spec-macros, no source_files.cpio, no debuginfo for kvmsmall. Other
  pesign users seen in recent aisrv logs: systemd, fwupd-efi, s390-tools (all
  log "No buildservice signing certificate"). Consequences: the staging prefix
  must stream (no in-memory cpio), the allow-list default stays at the kernel
  flavors first, and hashing 1.6 GB is on the signing stage (P9 if too slow);
  kernel-default is larger still.
- P1 signd CERT + signer.SSLCert(ctx, project, flavor) (inheritance,
  autoextend, cache by fingerprint+expiry); docs/specs/05-signd-protocol.md.
- P2 internal/cpio (newc reader/writer, regular files, TRAILER!!!) +
  pkg/signing/rsasign.go (SignCPIO, deny-list).
- P3 signing stage rsasign mode (Job.Mode, Job.Followup, FollowupFile per
  bs_signer:969-982, allow-list check, idempotent).
- P4 wire contracts (BuildInfo.SSLCert, BuildJob.Followup{File, Step, Inputs,
  LogKey, ProvenanceKey}, status followup_step; docs/specs/02).
- P5 worker phase 1 (needssslcertforbuild scan + cert, collect all OTHER files
  except _generated_buildreqs, OTHER/*.rpm as RPMs, staging prefix +
  _buildjob.json).
- P6 worker follow-up mode (inputs sha256-checked, excluded bsgo files, cert,
  recipe = Followup.File, same hermetic args, provenance from phase 1 with new
  subjects + internalParameters.followup).
- P7 jobstatus + server wiring (succeeded/HandleSigned paths, Followups.Enqueue
  in cmd/bsgo-server/followup.go, jobFromSpec SSLCert, flag D6, max steps,
  superseded jobs, flag off = identical behaviour).
- P8 CLI `bsgo project signkey sslcert <project> [--json]`, allow-list
  introspection, delete pkg/signd/efi, plan 02/03 notes.
- P9 (optional) RAWSIGNMANY bulk signing.
Status: P0-P8 done (cert format, CERT/SSLCert, internal/cpio, rsasign.go,
rsasign stage mode with AllowList, wire types and docs/specs/02, worker phase 1
and follow-up, jobstatus and server wiring, CLI, staging GC); not yet run on
aisrv (§7). P9 open.
Hackweek minimum: P0.1-P0.3, P1-P8 (P6 without log concatenation). Defer P9,
plain .rsasign, .dsc / *.followup.spec / mkosi follow-ups.

## 7. Test procedure on aisrv
Code first, flag second; rollback flag first.
1. Baseline: current kernel-kvmsmall RPM (.ko count, size, modinfo signer).
2. Deploy server, workers, signd, CLI with --sign-followup=false; restart;
   a normal rebuild behaves as before.
3. `bsgo project signkey sslcert SUSE:SLFO:1.2 --json`; openssl x509 -text.
4. Enable BSGO_SIGN_FOLLOWUP=1 (server unit), restart.
5. `bsgo package trigger SUSE:SLFO:1.2/kernel-source:kernel-kvmsmall --repo
   standard --arch x86_64 --priority high`.
6. States: building → signing → scheduled (followup 1/3) → building → signing
   → finished → succeeded; logs show the cert, rsasign creation,
   pesign-repackage, kernel-sign-file, zstd.
7. Final RPMs: .ko.zst > 0 and .ko = 0, smaller size; a module has
   `~Module signature appended~`, modinfo signer = cert CN, modsign-verify OK;
   vmlinuz signed with the project cert; /etc/uefi/certs cert = projectcert;
   rpm -K OK; provenance verifies with subjects = published RPM digests;
   debuginfo RPMs present.
8. Boot smoke test (qemu -kernel/-initrd): modules load without "module
   verification failed".
9. kernel-default (record signing duration; P9 if > ~5 min).
10. supermin retrigger: %check passes.
11. Other pesign users (grub2, shim, KMPs) only deliberately.
Rollback: --sign-followup=false + restart.

## 8. Risks
Signing oracle (mitigated by D3), cert acceptance (P0.1 + boot test), two
required halves (D6), pesign-obs-integration 1.1 vs 1.2 (P0.2), follow-up lost
on server restart (checker re-emits phase 1: full rebuild), disk/S3 volume of
rsasign cpios (GC grace > follow-up latency), signd throughput (P9), wider
blast radius once the flag is on, provenance spans two worker runs, supermin
may still fail for other reasons.

## 9. Evidence index
OBS: bs_signer l.66, 420-457, 753-819, 909, 922-944, 969-982, 1006-1009,
1031-1033, 1186-1196, 1278-1287; bs_worker l.1188-1194, 1264-1278, 4007-4022,
4036-4061, 4255-4279, 4987-5003, 5136-5138; bs_repserver l.2583-2591,
2621-2639; bs_srcserver l.2135-2195, 6345-6386; BSSrcServer/Signkey.pm l.83-127.
pesign-obs-integration: brp-99-pesign, pesign-repackage.spec.in,
pesign-gen-repackage-spec l.479-573. kernel: pool/kernel-source@cbbef8d7
kernel-kvmsmall.spec l.17, 24, 74, 159-175, 1302-1331, 1518-1565. bsgo:
pkg/worker/collect.go:20-30, pkg/signing/stage.go, jobstatus.go:275-369,
pkg/signd/rawsign.go, cmd/bsgo-server/jobsink.go, jobspec.go:25-66,
pkg/signer/signer.go:321.
