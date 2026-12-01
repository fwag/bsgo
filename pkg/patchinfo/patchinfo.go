// Package patchinfo is the OBS patchinfo model (BSXML.pm $patchinfo): it
// parses and verifies a _patchinfo file, decides when a patchinfo unit can be
// built (BSSched::BuildJob::Patchinfo), freezes the binaries it covers and
// renders the updateinfo <update> OBS writes for it. The package is pure: it
// does no I/O.
package patchinfo

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"regexp"
	"strings"
)

// File is the name of the patchinfo file inside a patchinfo package.
const File = "_patchinfo"

// Categories lists the values BSVerify.pm accepts for <category>.
var Categories = []string{"security", "recommended", "optional", "feature", "ptf", "no_updateinfo"}

// Issue is one <issue tracker="" id="">title</issue>.
type Issue struct {
	Tracker    string `xml:"tracker,attr"`
	ID         string `xml:"id,attr"`
	Documented string `xml:"documented,attr"`
	Title      string `xml:",chardata"`
}

// ReleaseTarget is a <releasetarget project="" repository=""/>.
type ReleaseTarget struct {
	Project    string `xml:"project,attr"`
	Repository string `xml:"repository,attr"`
}

type unknownElement struct {
	XMLName xml.Name
}

// Patchinfo is a parsed _patchinfo. Elements that OBS only tests for presence
// (seperate_build_arch, reboot_needed, ...) are pointers: non-nil when the
// element exists, pointing at its text.
type Patchinfo struct {
	XMLName  xml.Name `xml:"patchinfo"`
	Incident string   `xml:"incident,attr"`
	Version  string   `xml:"version,attr"`

	Packages       []string        `xml:"package"`
	Binaries       []string        `xml:"binary"`
	ReleaseTargets []ReleaseTarget `xml:"releasetarget"`
	Issues         []Issue         `xml:"issue"`

	Category    string `xml:"category"`
	Rating      string `xml:"rating"`
	Name        string `xml:"name"`
	Summary     string `xml:"summary"`
	Description string `xml:"description"`
	Message     string `xml:"message"`
	SwampID     string `xml:"swampid"`
	Packager    string `xml:"packager"`

	Retracted         *string `xml:"retracted"`
	Stopped           *string `xml:"stopped"`
	SeperateBuildArch *string `xml:"seperate_build_arch"`
	BlockedInProduct  *string `xml:"blocked_in_product"`
	EmbargoDate       *string `xml:"embargo_date"`
	ZyppRestartNeeded *string `xml:"zypp_restart_needed"`
	RebootNeeded      *string `xml:"reboot_needed"`
	ReloginNeeded     *string `xml:"relogin_needed"`

	Unknown []unknownElement `xml:",any"`
}

// Parse reads a _patchinfo and verifies it (BSVerify.pm verify_patchinfo).
// Elements outside the BSXML schema are an error, like in OBS.
func Parse(data []byte) (*Patchinfo, error) {
	var p Patchinfo
	dec := xml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", File, err)
	}
	if len(p.Unknown) > 0 {
		return nil, fmt.Errorf("%s: unknown element <%s>", File, p.Unknown[0].XMLName.Local)
	}
	if err := p.Verify(); err != nil {
		return nil, err
	}
	return &p, nil
}

var (
	projectRe = regexp.MustCompile(`^[A-Za-z0-9_+\-][A-Za-z0-9_+\-.:]*$`)
	repoRe    = regexp.MustCompile(`^[A-Za-z0-9_+\-][A-Za-z0-9_+\-.:]*$`)
)

// Verify applies the checks of BSVerify.pm verify_patchinfo: the optional
// name is a file name, the category one of Categories, and release targets
// name valid projects and repositories.
func (p *Patchinfo) Verify() error {
	if p.Name != "" {
		if err := verifyFilename(p.Name); err != nil {
			return fmt.Errorf("%s: name: %w", File, err)
		}
	}
	if p.Category != "" && !isCategory(p.Category) {
		return fmt.Errorf("%s: invalid category %q", File, p.Category)
	}
	for _, rt := range p.ReleaseTargets {
		if !projectRe.MatchString(rt.Project) {
			return fmt.Errorf("%s: invalid releasetarget project %q", File, rt.Project)
		}
		if rt.Repository != "" && !repoRe.MatchString(rt.Repository) {
			return fmt.Errorf("%s: invalid releasetarget repository %q", File, rt.Repository)
		}
	}
	return nil
}

func isCategory(c string) bool {
	for _, k := range Categories {
		if k == c {
			return true
		}
	}
	return false
}

func verifyFilename(name string) error {
	switch {
	case strings.HasPrefix(name, "."):
		return fmt.Errorf("file name %q must not start with a dot", name)
	case strings.ContainsAny(name, "/\x00"):
		return fmt.Errorf("file name %q is illegal", name)
	}
	for _, r := range name {
		if r < 0x20 {
			return fmt.Errorf("file name %q is illegal", name)
		}
	}
	return nil
}
