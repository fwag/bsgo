package signing

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/openSUSE/bsgo/internal/cpio"
	"github.com/openSUSE/bsgo/pkg/signer"
)

type testEntry struct {
	name  string
	mode  uint32
	nlink uint32
	data  string
}

func regular(name, data string) testEntry { return testEntry{name, cpio.ModeRegular | 0o644, 1, data} }

func buildArchive(t *testing.T, entries ...testEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := cpio.NewWriter(&buf)
	for i, e := range entries {
		h := &cpio.Header{Name: e.name, Mode: e.mode, NLink: e.nlink, Ino: uint32(i + 1), MTime: 1700000000, Size: int64(len(e.data))}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// pgpDocument returns document || the OpenPGP v4 trailer a real signature of
// the project key over it would hash.
func pgpDocument(t *testing.T, sg *signer.Signer, document string) string {
	t.Helper()
	trailer, err := sg.Trailer(context.Background(), "p", "", signer.DigestRequest{
		Hash: "sha256", SigType: signer.SigTypeBinary, Created: time.Unix(1700000000, 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	return document + string(trailer)
}

func be(n int, v uint64) string {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, v)
	return string(b[8-n:])
}

func TestSignCPIOSignsEveryEntry(t *testing.T) {
	ctx := context.Background()
	sg := newSigner(t, signer.Config{})
	key, err := sg.ResolveKey(ctx, "p", "")
	if err != nil {
		t.Fatal(err)
	}
	pub := publicKey(t, key.PublicKeyArmored)

	files := []testEntry{
		regular("lib/modules/6.12/a.ko", "module a"),
		regular("lib/modules/6.12/b.ko", strings.Repeat("b", 5000)),
		regular("boot/vmlinuz", ""),
		regular("./with/dotslash", "x"),
	}
	var out bytes.Buffer
	n, err := SignCPIO(ctx, bytes.NewReader(buildArchive(t, files...)), &out, RawDigestSigner(sg, "p", ""))
	if err != nil || n != len(files) {
		t.Fatalf("SignCPIO = %d, %v", n, err)
	}
	r := cpio.NewReader(&out)
	for _, f := range files {
		h, err := r.Next()
		if err != nil {
			t.Fatal(err)
		}
		if h.Name != f.name+".sig" || !h.IsRegular() || h.MTime != 1700000000 {
			t.Fatalf("entry %+v does not mirror %q", h, f.name)
		}
		sig, err := io.ReadAll(r)
		if err != nil || int64(len(sig)) != h.Size {
			t.Fatalf("reading %s: %v", h.Name, err)
		}
		digest := sha256.Sum256([]byte(f.data))
		if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
			t.Fatalf("signature of %s does not verify: %v", f.name, err)
		}
	}
	if _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("extra entries after the last signature: %v", err)
	}
}

func TestSignCPIOEmptyArchive(t *testing.T) {
	var out bytes.Buffer
	n, err := SignCPIO(context.Background(), bytes.NewReader(buildArchive(t)), &out, failSigner(t))
	if err != nil || n != 0 {
		t.Fatalf("SignCPIO = %d, %v", n, err)
	}
	if _, err := cpio.NewReader(&out).Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("not an empty archive: %v", err)
	}
}

func failSigner(t *testing.T) DigestSigner {
	return func(context.Context, []byte) ([]byte, error) {
		t.Error("signer called for a refused or missing entry")
		return nil, errors.New("must not be called")
	}
}

func TestSignCPIODenyList(t *testing.T) {
	sg := newSigner(t, signer.Config{})
	pae := "DSSEv1 28 application/vnd.in-toto+json 2 {}"
	big := strings.Repeat("z", 100)
	tests := []struct {
		name  string
		entry testEntry
	}{
		{"DSSE pre-authentication encoding", regular("a", pae)},
		{"DSSE magic only", regular("a", "DSSEv1 ")},
		{"real OpenPGP v4 trailer", regular("a", pgpDocument(t, sg, "document"))},
		{"empty document with v4 trailer", regular("a", pgpDocument(t, sg, ""))},
		{"v4 trailer shape", regular("a", big+"\x04\xff"+be(4, 12))},
		{"v4 minimal header", regular("a", big+"\x04\xff"+be(4, 6))},
		{"v5 trailer shape", regular("a", big+"\x05\xff"+be(8, 20))},
		{"v6 trailer shape", regular("a", big+"\x06\xff"+be(4, 20))},
		{"directory", testEntry{"d", cpio.ModeDir | 0o755, 1, ""}},
		{"symlink", testEntry{"l", cpio.ModeSymlink | 0o777, 1, "target"}},
		{"hard link", testEntry{"h", cpio.ModeRegular | 0o644, 2, "data"}},
		{"absolute name", regular("/etc/passwd", "x")},
		{"parent directory name", regular("lib/../../etc/x", "x")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			archive := buildArchive(t, regular("ok", "fine"), tt.entry)
			calls := 0
			n, err := SignCPIO(context.Background(), bytes.NewReader(archive), &out, func(context.Context, []byte) ([]byte, error) {
				calls++
				return []byte("sig"), nil
			})
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("err = %v, want ErrRefused", err)
			}
			if n != 1 || calls != 1 {
				t.Fatalf("signed %d entries with %d calls; the refused entry must not be signed", n, calls)
			}
		})
	}
}

func TestSignCPIOAcceptsLookalikes(t *testing.T) {
	big := strings.Repeat("z", 100)
	tests := []struct{ name, data string }{
		{"DSSE magic without the blank", "DSSEv1x rest"},
		{"DSSE inside", "xDSSEv1 rest"},
		{"v4 marker with an implausible length", big + "\x04\xff" + be(4, 0xffffffff)},
		{"v4 marker with a too small length", big + "\x04\xff" + be(4, 3)},
		{"v4 marker longer than the content", "\x04\xff" + be(4, 7)},
		{"trailer not at the end", big + "\x04\xff" + be(4, 12) + "tail"},
		{"v5 marker with a 4 byte length", big + "\x05\xff" + be(4, 20)},
		{"short content", "ab"},
		{"ELF magic", "\x7fELF" + big},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			n, err := SignCPIO(context.Background(), bytes.NewReader(buildArchive(t, regular("a", tt.data))), &out,
				func(context.Context, []byte) ([]byte, error) { return []byte("sig"), nil })
			if err != nil || n != 1 {
				t.Fatalf("SignCPIO = %d, %v", n, err)
			}
		})
	}
}

func TestSignCPIOErrors(t *testing.T) {
	archive := buildArchive(t, regular("a", "x"))
	tests := []struct {
		name string
		in   []byte
		sign DigestSigner
	}{
		{"truncated archive", archive[:len(archive)-130], failSigner(t)},
		{"signer failure", archive, func(context.Context, []byte) ([]byte, error) { return nil, errors.New("signd down") }},
		{"garbage", []byte("not a cpio archive, at all, no no no no no no no no no no no no no no no no no no no no no no no no no no no no no"), failSigner(t)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := SignCPIO(context.Background(), bytes.NewReader(tt.in), io.Discard, tt.sign)
			if err == nil || errors.Is(err, ErrRefused) {
				t.Fatalf("err = %v, want a read or signing error", err)
			}
		})
	}
}

// TestSignCPIOOpenSSL verifies the signatures the way pesign-repackage.spec
// does: GNU cpio extracts the .sig archive and openssl recovers each
// signature with the public key of the project certificate. Skipped when
// cpio or openssl is missing.
func TestSignCPIOOpenSSL(t *testing.T) {
	cpioBin, err := exec.LookPath("cpio")
	if err != nil {
		t.Skip("cpio not installed")
	}
	openssl, err := exec.LookPath("openssl")
	if err != nil {
		t.Skip("openssl not installed")
	}
	ctx := context.Background()
	sg := newSigner(t, signer.Config{})
	certPEM, _, err := sg.SSLCert(ctx, "p", "")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	crt := filepath.Join(dir, "cert.crt")
	if err := os.WriteFile(crt, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	pubPEM, err := exec.Command(openssl, "x509", "-in", crt, "-noout", "-pubkey").Output()
	if err != nil {
		t.Fatal(err)
	}
	pubFile := filepath.Join(dir, "cert.pub")
	if err := os.WriteFile(pubFile, pubPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	var sigs bytes.Buffer
	files := []testEntry{regular("lib/modules/a.ko", "module a"), regular("boot/vmlinuz", strings.Repeat("k", 777))}
	if _, err := SignCPIO(ctx, bytes.NewReader(buildArchive(t, files...)), &sigs, RawDigestSigner(sg, "p", "")); err != nil {
		t.Fatal(err)
	}
	extract := filepath.Join(dir, "rsasigned")
	if err := os.Mkdir(extract, 0o750); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(cpioBin, "-idm", "--quiet")
	cmd.Dir = extract
	cmd.Stdin = &sigs
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cpio -i: %v\n%s", err, out)
	}
	for _, f := range files {
		recovered, err := exec.Command(openssl, "pkeyutl", "-verifyrecover", "-pubin", "-inkey", pubFile,
			"-in", filepath.Join(extract, f.name+".sig")).Output()
		if err != nil {
			t.Fatalf("openssl cannot recover the signature of %s: %v", f.name, err)
		}
		digest := sha256.Sum256([]byte(f.data))
		if !bytes.HasSuffix(recovered, digest[:]) {
			t.Fatalf("%s: recovered DigestInfo does not end with sha256 of the content", f.name)
		}
	}
}

func publicKey(t *testing.T, armored string) *rsa.PublicKey {
	t.Helper()
	ring, err := openpgp.ReadArmoredKeyRing(strings.NewReader(armored))
	if err != nil {
		t.Fatal(err)
	}
	pub, ok := ring[0].PrimaryKey.PublicKey.(*rsa.PublicKey)
	if !ok {
		t.Fatal("not an RSA key")
	}
	return pub
}
