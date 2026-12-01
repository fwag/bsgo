package signing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/openSUSE/bsgo/pkg/scheduler/indexer"
	"github.com/openSUSE/bsgo/pkg/signer"
)

// CertSource provides the project certificate (_projectcert.crt); *signer.Signer
// satisfies it.
type CertSource interface {
	SSLCert(ctx context.Context, project, flavor string) (certPEM []byte, fingerprint string, err error)
}

var (
	// errRSASignNotAllowed is the failure of a job whose package is not on the
	// allow-list. The server decides before it asks for signing, so this only
	// happens when the two disagree; it is a defense in depth.
	errRSASignNotAllowed = errors.New("rsasign: not allowed")
	errNoRSASignSetup    = errors.New("signing stage has no allow-list, raw signer or certificate source for rsasign")
)

// signRSASign is one attempt of rsasign mode: it signs every *.cpio.rsasign
// archive of the job into a *.cpio.rsasign.sig next to it, uploads the project
// certificate as _projectcert.crt next to them and returns the artifact list
// with both added. Only the rsasign archives are signed, never the RPMs or the
// provenance of this phase (bs_signer signjob). The result is a function of
// the archives and the key alone (RSA PKCS#1 v1.5 and the certificate are
// deterministic), so a retry or a redelivery uploads identical objects.
func (s *Stage) signRSASign(ctx context.Context, j Job) ([]indexer.Artifact, error) {
	if s.Allow == nil || s.Raw == nil || s.Certs == nil {
		return nil, errNoRSASignSetup
	}
	if !s.Allow.Allowed(j.Project, j.Package) {
		return nil, fmt.Errorf("%w for %s in %s", errRSASignNotAllowed, j.Package, j.Project)
	}
	var archives []indexer.Artifact
	for _, a := range j.Artifacts {
		if strings.HasSuffix(a.Filename, rsasignExt) {
			if err := safeName(a.Filename); err != nil {
				return nil, err
			}
			archives = append(archives, a)
		}
	}
	if len(archives) == 0 {
		return nil, errors.New("rsasign job has no .cpio.rsasign archive")
	}
	dir, cleanup, err := s.workDir()
	if err != nil {
		return nil, err
	}
	defer cleanup()

	updated := map[string]indexer.Artifact{}
	sign := RawDigestSigner(s.Raw, j.Project, signer.DefaultFlavor)
	for _, a := range archives {
		sig, err := s.signArchive(ctx, dir, a, sign)
		if err != nil {
			return nil, err
		}
		updated[sig.Filename] = sig
	}
	cert, err := s.uploadCert(ctx, dir, j, archives[0])
	if err != nil {
		return nil, err
	}
	updated[cert.Filename] = cert
	return mergeArtifacts(j.Artifacts, updated), nil
}

// workDir creates the per-job working directory below TempRoot.
func (s *Stage) workDir() (dir string, cleanup func(), err error) {
	if s.TempRoot != "" {
		if err := os.MkdirAll(s.TempRoot, 0o750); err != nil {
			return "", nil, err
		}
	}
	dir, err = os.MkdirTemp(s.TempRoot, "bsgo-signing-*")
	if err != nil {
		return "", nil, err
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

// signArchive downloads one archive, checks it against the sha256 the worker
// reported, signs it entry by entry and uploads the signature archive next to
// it.
func (s *Stage) signArchive(ctx context.Context, dir string, a indexer.Artifact, sign DigestSigner) (indexer.Artifact, error) {
	in := filepath.Join(dir, a.Filename)
	if err := s.Objects.DownloadFile(ctx, a.S3Key, in); err != nil {
		return indexer.Artifact{}, fmt.Errorf("downloading %s: %w", a.S3Key, err)
	}
	sigPath := in + sigExt
	sum, err := signFile(ctx, in, sigPath, sign)
	if err != nil {
		return indexer.Artifact{}, fmt.Errorf("signing %s: %w", a.Filename, err)
	}
	if sum != a.SHA256 {
		return indexer.Artifact{}, fmt.Errorf("%s has sha256 %s, the worker reported %s", a.Filename, sum, a.SHA256)
	}
	return s.upload(ctx, sigPath, path.Join(path.Dir(a.S3Key), a.Filename+sigExt), a.Filename+sigExt)
}

// signFile runs SignCPIO from in to out and returns the sha256 of the whole of
// in, computed in the same pass.
func signFile(ctx context.Context, in, out string, sign DigestSigner) (string, error) {
	src, err := os.Open(in) // #nosec G304 -- inside the stage's private work directory
	if err != nil {
		return "", err
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) // #nosec G304 -- same
	if err != nil {
		return "", err
	}
	h := sha256.New()
	tee := io.TeeReader(src, h)
	if _, err := SignCPIO(ctx, tee, dst, sign); err != nil {
		_ = dst.Close()
		return "", err
	}
	if _, err := io.Copy(io.Discard, tee); err != nil { // bytes after the trailer
		_ = dst.Close()
		return "", err
	}
	if err := dst.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// uploadCert writes the project certificate next to the archives.
func (s *Stage) uploadCert(ctx context.Context, dir string, j Job, near indexer.Artifact) (indexer.Artifact, error) {
	pemBytes, _, err := s.Certs.SSLCert(ctx, j.Project, signer.DefaultFlavor)
	if err != nil {
		return indexer.Artifact{}, fmt.Errorf("creating the certificate of %s: %w", j.Project, err)
	}
	local := filepath.Join(dir, ProjectCert)
	if err := os.WriteFile(local, pemBytes, 0o600); err != nil {
		return indexer.Artifact{}, err
	}
	return s.upload(ctx, local, path.Join(path.Dir(near.S3Key), ProjectCert), ProjectCert)
}
