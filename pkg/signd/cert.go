package signd

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
)

// The certificate is the X.509 form of a project key that obs-signd's
// "sign -C" produces (obs-sign sign.c createcert, x509.c x509_tbscert). The
// build tools (pesign-obs-integration) load it as _projectcert.crt and
// verify RSA signatures against it. The layout below mirrors sign.c byte for
// byte, with one deliberate difference: the serial is derived from the
// OpenPGP fingerprint instead of random bytes, so the certificate of a key is
// deterministic.

const (
	maxCNBytes    = 64  // RFC 3280 ub-common-name
	maxEmailBytes = 128 // RFC 3280 ub-emailaddress-length

	tagInteger     = 0x02
	tagBitString   = 0x03
	tagOctetString = 0x04
	tagUTF8String  = 0x0c
	tagIA5String   = 0x16
	tagUTCTime     = 0x17
	tagGenTime     = 0x18
	tagSequence    = 0x30
	tagSet         = 0x31
	tagCtxVersion  = 0xa0
	tagCtxExts     = 0xa3
)

var (
	// version [0] INTEGER 2 (v3)
	derVersion3 = []byte{0xa0, 0x03, 0x02, 0x01, 0x02}
	// AlgorithmIdentifier sha256WithRSAEncryption, parameters NULL
	derSigAlgSHA256RSA = []byte{0x30, 0x0d, 0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x01, 0x0b, 0x05, 0x00}
	// AlgorithmIdentifier rsaEncryption, parameters NULL
	derRSAEncryption = []byte{0x30, 0x0d, 0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x01, 0x01, 0x05, 0x00}
	derOIDCommonName = []byte{0x06, 0x03, 0x55, 0x04, 0x03}
	derOIDEmail      = []byte{0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x09, 0x01}

	// basicConstraints, critical, CA:FALSE
	derExtBasicConstraints = []byte{0x30, 0x0c, 0x06, 0x03, 0x55, 0x1d, 0x13, 0x01, 0x01, 0xff, 0x04, 0x02, 0x30, 0x00}
	// keyUsage, critical, digitalSignature and keyCertSign
	derExtKeyUsage = []byte{0x30, 0x0e, 0x06, 0x03, 0x55, 0x1d, 0x0f, 0x01, 0x01, 0xff, 0x04, 0x04, 0x03, 0x02, 0x02, 0x84}
	// extendedKeyUsage, codeSigning
	derExtExtKeyUsage = []byte{0x30, 0x13, 0x06, 0x03, 0x55, 0x1d, 0x25, 0x04, 0x0c, 0x30, 0x0a, 0x06, 0x08, 0x2b, 0x06, 0x01, 0x05, 0x05, 0x07, 0x03, 0x03}
)

// der wraps the concatenated contents in a DER TLV with the given tag.
func der(tag byte, parts ...[]byte) []byte {
	content := bytes.Join(parts, nil)
	out := []byte{tag}
	n := len(content)
	switch {
	case n < 0x80:
		out = append(out, byte(n))
	case n < 0x100:
		out = append(out, 0x81, byte(n))
	case n < 0x10000:
		out = append(out, 0x82, byte(n>>8&0xff), byte(n&0xff))
	default:
		out = append(out, 0x83, byte(n>>16&0xff), byte(n>>8&0xff), byte(n&0xff))
	}
	return append(out, content...)
}

func derInt(n *big.Int) []byte {
	b := n.Bytes()
	if len(b) == 0 || b[0] >= 0x80 {
		b = append([]byte{0}, b...)
	}
	return der(tagInteger, b)
}

// derTime encodes UTCTime for 1950 to 2049 and GeneralizedTime otherwise.
func derTime(t time.Time) ([]byte, error) {
	t = t.UTC()
	if t.Year() < 0 || t.Year() > 9999 {
		return nil, fmt.Errorf("certificate time %s out of range", t.Format(time.RFC3339))
	}
	if t.Year() >= 1950 && t.Year() < 2050 {
		return der(tagUTCTime, []byte(t.Format("060102150405Z"))), nil
	}
	return der(tagGenTime, []byte(t.Format("20060102150405Z"))), nil
}

// certSizeLimit cuts s to at most limit bytes, ending in "...", the way
// sign.c certsizelimit does (without splitting a UTF-8 sequence).
func certSizeLimit(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	pos := limit - 4
	for i := 0; i < 3 && pos > 0 && s[pos]&0xc0 == 0x80; i++ {
		pos--
	}
	return s[:pos] + "..."
}

// splitUserID splits an OpenPGP user ID "Name (comment) <email>" into the
// certificate common name and email like sign.c does.
func splitUserID(uid string) (name, email string, err error) {
	if !strings.HasSuffix(uid, ">") {
		return "", "", errors.New("user id does not end with an email")
	}
	uid = strings.TrimSuffix(uid, ">")
	i := strings.LastIndex(uid, "<")
	if i <= 0 {
		return "", "", errors.New("user id does not end with an email")
	}
	name = strings.TrimRight(uid[:i], " \t")
	return certSizeLimit(name, maxCNBytes), certSizeLimit(uid[i+1:], maxEmailBytes), nil
}

// derName encodes issuer and subject: the common name and the email address
// as two single-attribute RDNs.
func derName(cn, email string) []byte {
	var rdns [][]byte
	if cn != "" {
		rdns = append(rdns, der(tagSet, der(tagSequence, derOIDCommonName, der(tagUTF8String, []byte(cn)))))
	}
	if email != "" {
		tag := byte(tagIA5String)
		for i := 0; i < len(email); i++ {
			if email[i] >= 0x80 {
				tag = tagUTF8String
				break
			}
		}
		rdns = append(rdns, der(tagSet, der(tagSequence, derOIDEmail, der(tag, []byte(email)))))
	}
	return der(tagSequence, rdns...)
}

// derSerial derives the certificate serial from the OpenPGP fingerprint:
// 20 bytes, top two bits forced to 01 as sign.c does for its random serial.
func derSerial(fingerprint []byte) []byte {
	serial := make([]byte, 20)
	copy(serial, fingerprint)
	serial[0] = serial[0]&0x3f | 0x40
	return der(tagInteger, serial)
}

type certInput struct {
	cn, email    string
	notBefore    time.Time
	notAfter     time.Time
	pub          *rsa.PublicKey
	fingerprint  []byte
	selfSignedBy *rsa.PrivateKey
}

func (in certInput) tbs() ([]byte, error) {
	nb, err := derTime(in.notBefore)
	if err != nil {
		return nil, err
	}
	na, err := derTime(in.notAfter)
	if err != nil {
		return nil, err
	}
	name := derName(in.cn, in.email)
	rsaPub := der(tagSequence, derInt(in.pub.N), derInt(big.NewInt(int64(in.pub.E))))
	spki := der(tagSequence, derRSAEncryption, der(tagBitString, []byte{0}, rsaPub))
	full := sha256.Sum256(rsaPub)
	keyID := full[:20] // RFC 7093 method 1: sign.c uses SHA-1 here
	ski := der(tagSequence, []byte{0x06, 0x03, 0x55, 0x1d, 0x0e}, der(tagOctetString, der(tagOctetString, keyID)))
	aki := der(tagSequence, []byte{0x06, 0x03, 0x55, 0x1d, 0x23},
		der(tagOctetString, der(tagSequence, der(0x80, keyID))))
	exts := der(tagCtxExts, der(tagSequence, derExtBasicConstraints, ski, aki, derExtKeyUsage, derExtExtKeyUsage))
	return der(tagSequence,
		derVersion3, derSerial(in.fingerprint), derSigAlgSHA256RSA, name,
		der(tagSequence, nb, na), name, spki, exts), nil
}

// buildCertificate returns the DER of the self-signed certificate.
func buildCertificate(in certInput) ([]byte, error) {
	tbs, err := in.tbs()
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(tbs)
	sig, err := rsa.SignPKCS1v15(nil, in.selfSignedBy, crypto.SHA256, digest[:])
	if err != nil {
		return nil, fmt.Errorf("signing certificate: %w", err)
	}
	// sign.c zero pads the signature to a multiple of 16 bytes.
	if pad := (16 - len(sig)%16) % 16; pad > 0 {
		sig = append(make([]byte, pad), sig...)
	}
	return der(tagSequence, tbs, derSigAlgSHA256RSA, der(tagBitString, []byte{0}, sig)), nil
}

// Certificate returns the PEM encoded self-signed X.509 certificate of a
// stored project key ("sign -C"): subject and issuer from the user ID, the
// RSA public key, valid from the creation of the self-signature (at most
// now) until the key expires. Keys without expiry and expired keys are
// refused, like sign -C.
func (e *SignEngine) Certificate(enc string, now time.Time) ([]byte, error) {
	ent, err := e.loadEntity(enc)
	if err != nil {
		return nil, err
	}
	return certificateOf(ent, now)
}

func certificateOf(ent *openpgp.Entity, now time.Time) ([]byte, error) {
	priv, ok := ent.PrivateKey.PrivateKey.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("certificates need an RSA key")
	}
	id := ent.PrimaryIdentity()
	if id == nil || id.SelfSignature == nil || id.UserId == nil {
		return nil, errors.New("key has no self-signed user id")
	}
	notAfter := keyExpiry(ent)
	if notAfter.IsZero() {
		return nil, errors.New("key does not expire")
	}
	if !notAfter.After(now) {
		return nil, fmt.Errorf("signing key expired at %s, extend it first", notAfter.UTC().Format(time.RFC3339))
	}
	notBefore := id.SelfSignature.CreationTime
	if notBefore.After(now) {
		notBefore = now
	}
	cn, email, err := splitUserID(id.UserId.Id)
	if err != nil {
		return nil, err
	}
	cert, err := buildCertificate(certInput{
		cn: cn, email: email, notBefore: notBefore.Truncate(time.Second), notAfter: notAfter,
		pub: &priv.PublicKey, fingerprint: ent.PrimaryKey.Fingerprint, selfSignedBy: priv,
	})
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), nil
}
