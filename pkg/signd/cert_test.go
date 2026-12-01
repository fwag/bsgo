package signd_test

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openSUSE/bsgo/pkg/signd"
)

func parseCert(t *testing.T, certPEM []byte) *x509.Certificate {
	t.Helper()
	block, rest := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		t.Fatalf("not a single CERTIFICATE PEM block: %q", certPEM)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parsing certificate: %v", err)
	}
	return cert
}

func TestCertificateMatchesSignC(t *testing.T) {
	e := testEngine(t)
	tests := []struct {
		name, project, flavor string
		wantCN, wantEmail     string
	}{
		{"default flavor", "home:bot", "", "home:bot OBS Project", "home:bot@example.org"},
		{"flavor comment", "SUSE:SLFO:1.2", "ibs", "SUSE:SLFO:1.2 OBS Project (ibs)", "SUSE:SLFO:1.2@example.org"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := e.GenerateKey(tt.project, tt.flavor, 0)
			if err != nil {
				t.Fatal(err)
			}
			pemBytes, err := e.Certificate(m.EncryptedPrivateKey, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			cert := parseCert(t, pemBytes)

			if cert.Version != 3 || cert.SignatureAlgorithm != x509.SHA256WithRSA {
				t.Fatalf("version %d, algorithm %v", cert.Version, cert.SignatureAlgorithm)
			}
			if got := cert.Subject.CommonName; got != tt.wantCN {
				t.Fatalf("CN = %q, want %q", got, tt.wantCN)
			}
			if string(cert.RawSubject) != string(cert.RawIssuer) {
				t.Fatal("subject and issuer differ")
			}
			if len(cert.EmailAddresses) != 0 {
				// Go parses emailAddress attributes into the Name, not SANs.
				t.Fatalf("unexpected SAN emails %v", cert.EmailAddresses)
			}
			// CheckSignatureFrom refuses a CA:FALSE parent, so verify the raw signature.
			if err := cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature); err != nil {
				t.Fatalf("self-signature: %v", err)
			}
			if !cert.BasicConstraintsValid || cert.IsCA {
				t.Fatalf("basic constraints valid=%v ca=%v, want CA:FALSE", cert.BasicConstraintsValid, cert.IsCA)
			}
			if cert.KeyUsage != x509.KeyUsageDigitalSignature|x509.KeyUsageCertSign {
				t.Fatalf("key usage %v", cert.KeyUsage)
			}
			if len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageCodeSigning {
				t.Fatalf("ext key usage %v", cert.ExtKeyUsage)
			}
			if len(cert.SubjectKeyId) != 20 || string(cert.SubjectKeyId) != string(cert.AuthorityKeyId) {
				t.Fatalf("subject/authority key ids %x / %x", cert.SubjectKeyId, cert.AuthorityKeyId)
			}
			if !cert.NotAfter.Equal(m.ExpiresAt) {
				t.Fatalf("NotAfter %v, key expires %v", cert.NotAfter, m.ExpiresAt)
			}
			if d := time.Since(cert.NotBefore); d < 0 || d > time.Hour {
				t.Fatalf("NotBefore %v not just now", cert.NotBefore)
			}
			wantPub := keyring(t, m.PublicKeyArmored)[0].PrimaryKey.PublicKey.(*rsa.PublicKey)
			if !cert.PublicKey.(*rsa.PublicKey).Equal(wantPub) {
				t.Fatal("certificate carries another public key than the OpenPGP key")
			}
			if b := cert.Raw[len(cert.Raw)-1-len(cert.Signature):]; len(cert.Signature)%16 != 0 || len(b) == 0 {
				t.Fatalf("signature length %d is not a multiple of 16", len(cert.Signature))
			}
			// Serial: fingerprint bytes with the top bits of sign.c.
			if cert.SerialNumber.BitLen() != 159 {
				t.Fatalf("serial has %d bits, want 159 (0x40 top byte)", cert.SerialNumber.BitLen())
			}
			if again, _ := e.Certificate(m.EncryptedPrivateKey, time.Now()); string(again) != string(pemBytes) {
				t.Fatal("certificate is not deterministic")
			}
			if !strings.HasPrefix(string(pemBytes), "-----BEGIN CERTIFICATE-----\n") {
				t.Fatal("not PEM")
			}
		})
	}
}

func TestCertificateStableAcrossExtend(t *testing.T) {
	e := testEngine(t)
	m, err := e.GenerateKey("demo", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	before := parseCert(t, mustCert(t, e, m.EncryptedPrivateKey))
	ext, err := e.ExtendKey(m.EncryptedPrivateKey, 800, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	after := parseCert(t, mustCert(t, e, ext.EncryptedPrivateKey))
	if before.SerialNumber.Cmp(after.SerialNumber) != 0 {
		t.Fatal("serial changed on extend")
	}
	if !after.NotAfter.After(before.NotAfter) {
		t.Fatal("extend did not move NotAfter")
	}
}

func mustCert(t *testing.T, e *signd.SignEngine, enc string) []byte {
	t.Helper()
	c, err := e.Certificate(enc, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCertificateRejects(t *testing.T) {
	e := testEngine(t)
	m, err := e.GenerateKey("demo", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Certificate("00", time.Now()); err == nil {
		t.Error("bad key blob accepted")
	}
	if _, err := e.Certificate(m.EncryptedPrivateKey, m.ExpiresAt.Add(time.Hour)); err == nil {
		t.Error("expired key accepted")
	}
}

func TestCertificateOverProtocol(t *testing.T) {
	e := testEngine(t)
	m, err := e.GenerateKey("demo", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	client := signd.NewClient(startServer(t, e))
	got, err := client.Certificate(context.Background(), m.EncryptedPrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	if parseCert(t, got).Subject.CommonName != "demo OBS Project" {
		t.Fatalf("unexpected certificate %q", got)
	}
	if _, err := client.Certificate(context.Background(), "00"); err == nil {
		t.Fatal("bad key blob accepted")
	}
}

// TestCertificateOpenSSL checks the certificate with openssl, the tool
// pesign-repackage.spec uses (x509 -inform PEM -outform DER, rsautl). It is
// skipped when openssl is not installed.
func TestCertificateOpenSSL(t *testing.T) {
	openssl, err := exec.LookPath("openssl")
	if err != nil {
		t.Skip("openssl not installed")
	}
	e := testEngine(t)
	m, err := e.GenerateKey("demo", "ibs", 0)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	crt := filepath.Join(dir, "cert.crt")
	if err := os.WriteFile(crt, mustCert(t, e, m.EncryptedPrivateKey), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(openssl, "x509", "-in", crt, "-noout", "-text").CombinedOutput()
	if err != nil {
		t.Fatalf("openssl x509: %v\n%s", err, out)
	}
	for _, want := range []string{
		"Signature Algorithm: sha256WithRSAEncryption",
		"CN=demo OBS Project (ibs)",
		"emailAddress=demo@example.org",
		"CA:FALSE",
		"Digital Signature, Certificate Sign",
		"Code Signing",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("openssl output lacks %q:\n%s", want, out)
		}
	}
	verifyRSASignatureWithCert(t, openssl, dir, crt, e, m.EncryptedPrivateKey)
}

// verifyRSASignatureWithCert repeats the check of pesign-repackage.spec: a
// raw signature of the project key must be recoverable with the public key
// of the certificate.
func verifyRSASignatureWithCert(t *testing.T, openssl, dir, crt string, e *signd.SignEngine, enc string) {
	t.Helper()
	pub, err := exec.Command(openssl, "x509", "-in", crt, "-noout", "-pubkey").Output()
	if err != nil {
		t.Fatalf("openssl x509 -pubkey: %v", err)
	}
	pubFile := filepath.Join(dir, "cert.pub")
	if err := os.WriteFile(pubFile, pub, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("content"))
	sig, err := e.SignRaw(enc, "sha256", digest[:], time.Now())
	if err != nil {
		t.Fatal(err)
	}
	sigFile := filepath.Join(dir, "content.sig")
	if err := os.WriteFile(sigFile, sig, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(openssl, "pkeyutl", "-verifyrecover", "-pubin", "-inkey", pubFile, "-in", sigFile).Output()
	if err != nil {
		t.Fatalf("openssl cannot recover the signature with the certificate key: %v", err)
	}
	if !bytes.HasSuffix(out, digest[:]) {
		t.Fatalf("recovered DigestInfo %x does not end with the digest", out)
	}
}

func TestCertificateLayoutOfSignC(t *testing.T) {
	e := testEngine(t)
	m, err := e.GenerateKey(strings.Repeat("p", 70), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	cert := parseCert(t, mustCert(t, e, m.EncryptedPrivateKey))

	// Extension order and criticality as x509_extensions emits them.
	want := []struct {
		oid      string
		critical bool
	}{
		{"2.5.29.19", true}, {"2.5.29.14", false}, {"2.5.29.35", false}, {"2.5.29.15", true}, {"2.5.29.37", false},
	}
	if len(cert.Extensions) != len(want) {
		t.Fatalf("%d extensions, want %d", len(cert.Extensions), len(want))
	}
	for i, w := range want {
		if got := cert.Extensions[i]; got.Id.String() != w.oid || got.Critical != w.critical {
			t.Errorf("extension %d = %s critical=%v, want %s critical=%v", i, got.Id, got.Critical, w.oid, w.critical)
		}
	}
	// Name: CN then emailAddress, two single-attribute RDNs.
	var rdns pkix.RDNSequence
	if _, err := asn1.Unmarshal(cert.RawSubject, &rdns); err != nil {
		t.Fatal(err)
	}
	if len(rdns) != 2 || len(rdns[0]) != 1 || len(rdns[1]) != 1 ||
		rdns[0][0].Type.String() != "2.5.4.3" || rdns[1][0].Type.String() != "1.2.840.113549.1.9.1" {
		t.Fatalf("unexpected name layout %v", rdns)
	}
	// certsizelimit keeps limit-4 bytes and adds "...": 63 bytes for CN.
	cn := cert.Subject.CommonName
	if len(cn) != 63 || !strings.HasSuffix(cn, "...") {
		t.Fatalf("CN %q (%d bytes) is not cut to 63 bytes ending in ...", cn, len(cn))
	}
}
