package signing

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/openSUSE/bsgo/internal/cpio"
)

// rsasign mode. pesign-obs-integration's brp-99-pesign copies every file that
// must be signed (kernel modules, PE images) into a newc cpio archive,
// X.cpio.rsasign. Signing it means a raw RSA PKCS#1 v1.5 signature over
// SHA-256 of each entry's content, stored as "<entry>.sig" in a second archive
// X.cpio.rsasign.sig (obs-sign "sign -O -h sha256 --bulk-cpio", bs_signer
// signrsa). The follow-up build embeds those signatures in the files.
//
// The same key signs the OpenPGP signatures of RPMs and the DSSE envelopes of
// provenance, and a raw PKCS#1 v1.5 signature over SHA-256(m) is exactly the
// RSA part of those signatures whenever m has the right shape. The content of
// an rsasign archive comes from a build, that is from untrusted code, so a
// build could ask for a signature that is valid as something else (a signing
// oracle). SignCPIO therefore refuses, per entry, the shapes that an RSA
// verifier of the project key would accept as another kind of signature:
//
//   - content starting with "DSSEv1 ": the DSSE pre-authentication encoding of
//     an in-toto statement (provenance);
//   - content ending with an OpenPGP v4, v5 or v6 hash trailer (0x04, 0x05 or
//     0x06, 0xFF, big-endian length of the signature header before it): an
//     OpenPGP signature over document || trailer, the signature of RPMs and
//     repomd.xml;
//   - entries that are not regular files, or that are hard links with data
//     elsewhere in the archive (nlink > 1), and unsafe entry names.
//
// OpenPGP v3 signatures hash document || type || time without a marker and
// cannot be recognized; they are the reason rsasign is also restricted to an
// allow-list of source packages (see AllowList).

// ErrRefused marks an rsasign entry that the deny-list refuses to sign.
var ErrRefused = errors.New("rsasign entry refused")

// refusal returns an error wrapping ErrRefused.
func refusal(entry, reason string) error {
	return fmt.Errorf("%w: %s: %s", ErrRefused, entry, reason)
}

// DigestSigner signs a SHA-256 digest with the project key and returns the
// raw RSA PKCS#1 v1.5 signature.
type DigestSigner func(ctx context.Context, digest []byte) ([]byte, error)

// RawDigestSigner adapts a RawSigner (RAWSIGN through bsgo-signd) to the
// signature of one project and flavor.
func RawDigestSigner(raw RawSigner, project, flavor string) DigestSigner {
	return func(ctx context.Context, digest []byte) ([]byte, error) {
		sig, _, err := raw.SignRaw(ctx, project, flavor, "sha256", digest)
		return sig, err
	}
}

// SignCPIO reads the rsasign archive in and writes the signature archive to
// out: for each entry, an entry named "<name>.sig" with the header of the
// original (like obs-sign) and the raw signature as content. It returns the
// number of signed entries. in is streamed, no entry is held in memory. An
// entry refused by the deny-list fails the whole archive with ErrRefused,
// before any signature is requested for it.
func SignCPIO(ctx context.Context, in io.Reader, out io.Writer, sign DigestSigner) (int, error) {
	r := cpio.NewReader(in)
	w := cpio.NewWriter(out)
	n := 0
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return n, fmt.Errorf("reading rsasign archive: %w", err)
		}
		if err := checkEntry(h); err != nil {
			return n, err
		}
		digest, err := hashEntry(h, r)
		if err != nil {
			return n, err
		}
		sig, err := sign(ctx, digest)
		if err != nil {
			return n, fmt.Errorf("signing %s: %w", h.Name, err)
		}
		sh := *h
		sh.Name += ".sig"
		sh.Size = int64(len(sig))
		if err := w.WriteHeader(&sh); err != nil {
			return n, err
		}
		if _, err := w.Write(sig); err != nil {
			return n, err
		}
		n++
	}
	return n, w.Close()
}

// checkEntry applies the header part of the deny-list.
func checkEntry(h *cpio.Header) error {
	if err := safeEntryName(h.Name); err != nil {
		return refusal(h.Name, err.Error())
	}
	if !h.IsRegular() {
		return refusal(h.Name, fmt.Sprintf("not a regular file (mode %o)", h.Mode))
	}
	if h.NLink > 1 {
		return refusal(h.Name, "hard link entries are not supported")
	}
	return nil
}

// safeEntryName rejects names that are absolute or climb out of the
// directory the signatures are extracted into.
func safeEntryName(name string) error {
	if name == "" || strings.HasPrefix(name, "/") {
		return errors.New("empty or absolute entry name")
	}
	for _, elem := range strings.Split(name, "/") {
		if elem == ".." {
			return errors.New("entry name has a parent directory element")
		}
	}
	return nil
}

// hashEntry streams the entry content into SHA-256 and applies the content
// part of the deny-list.
func hashEntry(h *cpio.Header, content io.Reader) ([]byte, error) {
	sum := sha256.New()
	var scan contentScan
	if _, err := io.Copy(io.MultiWriter(sum, &scan), content); err != nil {
		return nil, fmt.Errorf("reading %s: %w", h.Name, err)
	}
	if reason := scan.refusal(); reason != "" {
		return nil, refusal(h.Name, reason)
	}
	return sum.Sum(nil), nil
}

// dsseMagic starts every DSSE pre-authentication encoding.
const dsseMagic = "DSSEv1 "

// tailLen is the longest OpenPGP hash trailer: 0x05 0xFF + 8 byte length.
const tailLen = 10

// contentScan remembers the first and the last bytes of a stream and its
// length, which is all the content deny-list needs.
type contentScan struct {
	head [len(dsseMagic)]byte
	tail []byte
	n    int64
}

func (s *contentScan) Write(p []byte) (int, error) {
	if s.n < int64(len(s.head)) {
		copy(s.head[s.n:], p)
	}
	s.n += int64(len(p))
	s.tail = append(s.tail, p...)
	if len(s.tail) > tailLen {
		s.tail = append(s.tail[:0], s.tail[len(s.tail)-tailLen:]...)
	}
	return len(p), nil
}

// refusal returns the reason to refuse the scanned content, or "".
func (s *contentScan) refusal() string {
	if s.n >= int64(len(dsseMagic)) && string(s.head[:]) == dsseMagic {
		return `content starts with "DSSEv1 " (DSSE pre-authentication encoding)`
	}
	if v := s.pgpTrailerVersion(); v != 0 {
		return fmt.Sprintf("content ends with an OpenPGP v%d hash trailer", v)
	}
	return ""
}

// pgpTrailerVersion returns 4, 5 or 6 when the content ends with an OpenPGP
// hash trailer of that version, else 0. The length field must be plausible: at
// least the smallest signature header and at most what precedes the trailer,
// which keeps random binaries from matching (about 2^-40 per file).
func (s *contentScan) pgpTrailerVersion() byte {
	t := s.tail
	for _, c := range []struct {
		version          byte
		lenBytes, minLen int
	}{{4, 4, 6}, {6, 4, 8}, {5, 8, 8}} {
		size := 2 + c.lenBytes
		if len(t) < size || s.n < int64(size) {
			continue
		}
		tr := t[len(t)-size:]
		if tr[0] != c.version || tr[1] != 0xff {
			continue
		}
		var l uint64
		if c.lenBytes == 4 {
			l = uint64(binary.BigEndian.Uint32(tr[2:]))
		} else {
			l = binary.BigEndian.Uint64(tr[2:])
		}
		if l > math.MaxInt64 {
			continue
		}
		if int64(l) >= int64(c.minLen) && int64(l) <= s.n-int64(size) {
			return c.version
		}
	}
	return 0
}
