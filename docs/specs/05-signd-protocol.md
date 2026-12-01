# 05. bsgo-signd protocol and OpenPGP keys

Status: implemented (plan 02, S1). Code: `pkg/signd`, client side `pkg/signer`.

`bsgo-signd` is the only component that ever holds a project private key in
the clear. It speaks a line based text protocol over TCP (optional mTLS, CIDR
allow-list). Signatures are OpenPGP v4 (RFC 4880) so that zypper, dnf, gpg and
rpm accept them.

## Keys

- OpenPGP v4 RSA primary key, default 4096 bits, certify and sign capable, no
  subkeys, SHA-256 preferred hash.
- User ID `<project> OBS Project <project@OBSNAME>`; for a flavor other than
  `default` the flavor is added as the comment: `<project> OBS Project
  (<flavor>) <project@OBSNAME>`. `OBSNAME` defaults to `bsgo`
  (`bsgo-signd --obs-name`).
- Expiry 800 days by default (`--key-days`), like OBS `Signkey.pm`. A key can
  be extended; the fingerprint stays the same.
- At rest: the OpenPGP private entity is serialized, then AES-256-GCM
  encrypted with the master key (`MasterKey`). Same trust model as OBS: the
  `_signkey` is encrypted to the signd master key.
- signd is stateless. The encrypted key (`enckey`, hex) is stored by the
  client in `project_signing_keys` and passed with every request, like
  `sign -P <keyfile>` in obs-signd. This keeps signd free of database
  access and horizontally scalable. The commands therefore take the key blob
  instead of `<project> <flavor>`; project and flavor are only needed to
  generate a key (user ID) and are resolved by `pkg/signer`.
- Signatures are deterministic: go-crypto's random salt notation is disabled.
  The salt would change the hashed trailer between the two protocol phases.

## Why two phases (digest signing)

An OpenPGP v4 signature hashes `document || trailer`, where the trailer is the
signature header and the hashed subpackets (creation time, issuer
fingerprint) followed by `04 ff <length>`. The signer cannot build the trailer
from a finished digest, because it is appended to the hash state. Options:

1. Client sends the whole document to signd. Simple, but large inputs (RPMs,
   ISOs) would cross the network and signd would parse untrusted data.
2. Two phases (chosen). The client asks signd for the trailer, hashes
   `document || trailer` itself and sends only the digest. signd rebuilds the
   identical signature parameters and signs the digest. The private key and
   the signature assembly stay in signd, the document never leaves the
   client. One design serves repomd.xml, provenance, checksums and the RPM
   helper.

Implementation: signd uses go-crypto `packet.Signature.Sign` with a
`hash.Hash` stand-in that records writes (the trailer) and returns the
client's digest from `Sum`. The trailer for TRAILER and SIGN is computed by
the same code from the same parameters, so both calls agree.

Like obs-signd, signd signs the digest it is given and cannot check what it
covers; access control is the CIDR list, mTLS and, later, token ACLs on the
callers. Only signature types 0 (binary document) and 1 (text document) are
accepted, so signd cannot be used to certify other keys. SHA-1 is refused.

## Commands

One command per line, fields separated by single spaces, case-insensitive
command names. Replies: `OK <fields>` or `ERROR: <message>`. Binary values are
hex encoded. A connection may carry several commands; `QUIT` closes it.

| Command | Reply fields |
|---|---|
| `GENKEY <project> [flavor] [days]` | key material |
| `PUBKEY <enckey>` | key material (same `enckey`) |
| `EXTEND <enckey> <days>` | key material with the new expiry |
| `TRAILER <enckey> <hashalgo> <sigtype> <created-unix>` | trailer (hex) |
| `SIGN <enckey> <hashalgo> <hexdigest> <sigtype> <created-unix> <armor\|binary>` | signature (hex) |
| `RAWSIGN <enckey> <hashalgo> <hexdigest>` | signature (hex) |
| `CERT <enckey>` | PEM certificate (hex) |
| `PING` | `PONG bsgo-signd ready` |
| `QUIT` | `BYE` |

Key material fields: armored public key (hex), `enckey`, fingerprint (upper
case hex), algorithm (`rsa4096`), expiry unix time (`0` none).

`hashalgo` is `sha256`, `sha384` or `sha512`. `created-unix` is the signature
creation time and must be identical in TRAILER and SIGN; use a fixed value for
reproducible signatures (RPM `-T buildtime` in OBS). `SIGN` refuses an expired
key (extend it first). `armor` returns an ASCII armored detached signature
(`-----BEGIN PGP SIGNATURE-----`), `binary` the raw signature packet as used
inside an RPM header.

`RAWSIGN` returns the bare RSA PKCS#1 v1.5 signature value over a digest
`H(message)` (no OpenPGP framing, no trailer; one phase). It exists for DSSE
envelopes of in-toto attestations (SLSA provenance, plan 02 S4), which carry a
raw signature like `bs_signer:dsse_sign`. `hashalgo` is `sha256`, `sha384` or
`sha512`; expired keys are refused and non-RSA keys are rejected. As with
`SIGN`, signd signs the digest it is given. Verification: `rsa.VerifyPKCS1v15`
with the RSA public key inside the OpenPGP public key.

`CERT` returns the self-signed X.509 certificate of a key as obs-signd's
`sign -C` prints it (PEM, hex encoded in the reply). It is the
`_projectcert.crt` that pesign-obs-integration embeds and checks raw RSA
signatures against (plan 07). The layout mirrors obs-sign `x509.c`: v3,
sha256WithRSAEncryption, issuer = subject = CN (user ID without the email,
at most 63 bytes) and emailAddress as two RDNs, validity from the user ID
self-signature creation (at most now) to the key expiry, extensions
basicConstraints (critical, CA:FALSE), subjectKeyIdentifier,
authorityKeyIdentifier, keyUsage (critical, digitalSignature + keyCertSign),
extendedKeyUsage codeSigning, signature zero padded to a multiple of 16
bytes. Differences from `sign -C`: the serial is the OpenPGP fingerprint with
the top two bits of the first byte forced to `01` (deterministic, unchanged by
`EXTEND`) instead of random, and the key identifiers are the leftmost 160 bits
of SHA-256 of the RSAPublicKey (RFC 7093 method 1) instead of SHA-1. Keys
without expiry, expired keys and non-RSA keys are refused. As with
`PUBKEY`, no document is involved: signd only signs the TBS certificate with the
project key.

Client flow for a detached signature:

```
TRAILER enckey sha256 0 1763200000   -> trailer
digest = SHA256(document || trailer)
SIGN enckey sha256 digest 0 1763200000 armor -> signature
```

## Client API (`pkg/signer`)

- `PublicKeyArmored(ctx, project, flavor)` for `repomd.xml.key`.
- `SignDetachedArmored(ctx, data, project, flavor)` for `repomd.xml.asc`
  (binary document, SHA-256, armored).
- `SignStream(ctx, project, flavor, reader, DigestRequest)` hashes a stream
  with the trailer and signs it (binary or armored).
- `Trailer` and `SignDigest` are the low-level calls for `bsgo-sign-helper`.
- `SignRaw(ctx, project, flavor, hashalgo, digest)` returns the raw RSA
  signature and the key fingerprint (DSSE).
- `SSLCert(ctx, project, flavor)` returns the PEM certificate of the signing
  key and its fingerprint (key inheritance and autoextension as for signing,
  cached per fingerprint and expiry, so it changes only when the key is
  extended).
- `ResolveKey`, `ExtendKey` for key management.

Key inheritance follows `bs_signer:getsignkey`: the project, then its parent
namespaces (`a:b:c`, `a:b`, `a`), the first project with a key of that flavor
wins. A project with no key anywhere gets one created for itself (disable
with `Config.NoAutoCreate`). A key that expires in less than 30 days
(`Config.ExtendBefore`) is extended by `Config.KeyDays` on use, like
`getsignkey autoextend=1`.

## RPM signing helper

`cmd/bsgo-sign-helper` is the gpg stand-in behind rpm's `%__gpg` (rpm 4.20: the
default `%__gpg_sign_cmd` runs `gpg --no-verbose --no-armor --no-secmem-warning
[--digest-algo=H] [-u NAME] -sbo SIGFILE -- PLAINTEXT`, where PLAINTEXT is `-`
for stdin). The signing stage calls `rpmsign --addsign --define '__gpg
<helper>' --define '_gpg_name <fingerprint>'`. The helper hashes the plaintext
plus trailer (`Signer.SignStream`), has signd sign the digest and writes the
binary signature packet to SIGFILE. Environment (set on the rpmsign process
only): `BSGO_SIGND_ADDR`, `BSGO_SIGN_PROJECT`, `BSGO_SIGN_FLAVOR`,
`BSGO_SIGN_ENCKEY` (encrypted key blob), `BSGO_SIGN_CREATED` (signature time),
optional `BSGO_SIGND_TLS_CERT/KEY`, `BSGO_SIGND_SERVER_CA`. The signature time
is the RPM build time (OBS `-T buildtime`), or the key creation time when that
is later (rpm rejects a signature older than its key), so signing is
reproducible. Armored output ends with a newline after the END line: rpm 4.20
refuses a key import without it.

## Storage

`project_signing_keys` (migration `00008_signing_keys_openpgp.sql`): the
existing `public_key_armored` and `fingerprint` columns now hold the armored
OpenPGP public key and the v4 fingerprint; `algo` and `expires_at` are new.
Rows written before the migration hold raw RSA keys (`algo = ''`). They are
treated as absent: `pkg/signer` skips them and creates a new OpenPGP key on
first use, which overwrites the row. No signature made with them was ever
published.

## Publisher use

`signer.RepoSigner` (`pkg/signer/service.go`) implements the publisher's
`MetadataSigner`: it signs `repomd.xml` with `SignDetachedArmored`, writes
`repomd.xml.asc` and `repomd.xml.key` outside the repodata directory and returns
their paths; `ErrNoKey` means unsigned. bsgo-server wiring is in
`cmd/bsgo-server/publisher_signing.go`.

## Provenance use

The signing stage (`pkg/signing/provenance.go`) signs the SLSA provenance of a
job as a DSSE envelope: `RAWSIGN` over SHA-256 of the DSSE pre-authentication
encoding `DSSEv1 <len type> <type> <len payload> <payload>`, `payloadType`
`application/vnd.in-toto+json`, `keyid` = the key fingerprint. The envelope
replaces `_slsa_provenance.json` in the artifact prefix and is published as
`<binary>.slsa_provenance.json` next to each binary. See plan 02, S4.

## Removed

The commands `SIGN_DIGEST` and `GEN_KEY` (raw RSA PKCS#1 signatures) no longer
exist.
