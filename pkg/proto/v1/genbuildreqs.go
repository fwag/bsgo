package v1

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// PhaseGenBuildReqs is the status phase of a job that stopped because the
// recipe generated build requires (%generate_buildrequires) that its build
// root does not contain. It is not a build failure: the scheduler stores the
// requires and builds the unit again with them (OBS code "genbuildreqs").
const PhaseGenBuildReqs = "GENBUILDREQS"

// MaxGenBuildReqsSize is the largest _generated_buildreqs file bs_worker
// accepts; a bigger one fails the job.
const MaxGenBuildReqsSize = 100000

// GenBuildReqsDigest is the identity of a _generated_buildreqs file: the
// sha256 of its content (OBS uses md5), as BuildInfo.GenBuildReqs holds it.
func GenBuildReqsDigest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// ValidateGenBuildReqs applies the checks of bs_worker to a generated
// build requires file: at most MaxGenBuildReqsSize bytes of printable ASCII
// and newlines.
func ValidateGenBuildReqs(content string) error {
	if len(content) > MaxGenBuildReqsSize {
		return fmt.Errorf("generated build requires are %d bytes, the limit is %d", len(content), MaxGenBuildReqsSize)
	}
	for i := 0; i < len(content); i++ {
		if c := content[i]; c != '\n' && (c < 0x20 || c > 0x7e) {
			return errors.New("generated build requires contain a character that is not printable ASCII")
		}
	}
	return nil
}

// ParseGenBuildReqs returns the requires of a generated build requires file,
// one per line; empty lines are dropped.
func ParseGenBuildReqs(content string) []string {
	var out []string
	for _, l := range strings.Split(content, "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}
