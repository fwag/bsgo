package patchinfo

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"time"
)

// BuildRequest asks for the build of one patchinfo unit in one prpa.
type BuildRequest struct {
	Project, Repo, Arch string
	// Unit is the patchinfo unit (the package name) and Tree its git tree id.
	Unit, Tree string
	Patchinfo  *Patchinfo
	// Listed are the units whose binaries are copied, as decided by Check.
	Listed []string
	// Now is the build time, the issued date of the update.
	Now time.Time
}

// BuildResult is what a build reports back.
type BuildResult struct {
	// Digest is the sha256 of the updateinfo.xml that was written.
	Digest string
}

// StateDigest condenses the updateinfo of a repository for the repository
// state hash: the sha256 over "<unit> <updateinfo digest>" lines in unit
// order, "" when there are none (OBS updateinfos_state).
func StateDigest(updateinfos map[string]string) string {
	if len(updateinfos) == 0 {
		return ""
	}
	units := make([]string, 0, len(updateinfos))
	for u := range updateinfos {
		units = append(units, u)
	}
	sort.Strings(units)
	var b strings.Builder
	for _, u := range units {
		b.WriteString(u + " " + updateinfos[u] + "\n")
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}
