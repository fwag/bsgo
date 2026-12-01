// Package updateinfo is the OBS updateinfo schema (BSXML.pm $updateinfo): the
// <update> a patchinfo build writes, and the <updates> document the publisher
// puts into repodata. The model is data only; Marshal writes the elements in
// the order OBS writes them, with literal newlines in text, so that the output
// is deterministic and reviewable.
package updateinfo

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"
	"unicode/utf8"
)

// TypeInternal marks updates the publisher never exposes.
const TypeInternal = "_internal"

// Updates is the root element.
type Updates struct {
	XMLName xml.Name `xml:"updates"`
	Updates []Update `xml:"update"`
}

// Update is one <update>. The attributes are From, Status, Type and Version.
type Update struct {
	From    string `xml:"from,attr,omitempty"`
	Status  string `xml:"status,attr,omitempty"`
	Type    string `xml:"type,attr,omitempty"`
	Version string `xml:"version,attr,omitempty"`

	ID          string      `xml:"id"`
	Title       string      `xml:"title"`
	Severity    string      `xml:"severity"`
	Release     string      `xml:"release"`
	Issued      *Date       `xml:"issued"`
	Updated     *Date       `xml:"updated"`
	Reboot      string      `xml:"reboot_suggested"`
	References  []Reference `xml:"references>reference"`
	Description string      `xml:"description"`
	Message     string      `xml:"message"`
	Packages    []Package   `xml:"pkglist>collection>package"`

	// PatchInfoRef ("project/package") and BlockedInProduct are OBS internal
	// extensions that ForPublish removes.
	PatchInfoRef     string `xml:"patchinforef"`
	BlockedInProduct string `xml:"blocked_in_product"`
}

// Date is the date attribute of <issued> and <updated>: epoch seconds in OBS.
type Date struct {
	Date string `xml:"date,attr"`
}

// Reference is a <reference> to an issue tracker entry.
type Reference struct {
	Href  string `xml:"href,attr"`
	ID    string `xml:"id,attr"`
	Title string `xml:"title,attr"`
	Type  string `xml:"type,attr"`
}

// Package is a <package> of the pkglist collection.
type Package struct {
	Name    string `xml:"name,attr"`
	Epoch   string `xml:"epoch,attr"`
	Version string `xml:"version,attr"`
	Release string `xml:"release,attr"`
	Arch    string `xml:"arch,attr"`
	Src     string `xml:"src,attr"`
	// EmbargoDate, SupportStatus and SupersededBy are OBS internal; ForPublish
	// removes them.
	EmbargoDate  string `xml:"embargo_date,attr"`
	SupportState string `xml:"supportstatus,attr"`
	SupersededBy string `xml:"superseded_by,attr"`

	Filename string `xml:"filename"`
	Reboot   string `xml:"reboot_suggested"`
	Restart  string `xml:"restart_suggested"`
	Relogin  string `xml:"relogin_suggested"`
}

// Unmarshal parses an updateinfo.xml document.
func Unmarshal(data []byte) ([]Update, error) {
	var u Updates
	if err := xml.Unmarshal(data, &u); err != nil {
		return nil, fmt.Errorf("parsing updateinfo: %w", err)
	}
	return u.Updates, nil
}

// Marshal renders an updateinfo.xml document, with an XML declaration.
func Marshal(updates []Update) []byte {
	var b bytes.Buffer
	b.WriteString(xml.Header)
	if len(updates) == 0 {
		b.WriteString("<updates/>\n")
		return b.Bytes()
	}
	b.WriteString("<updates>\n")
	for i := range updates {
		writeUpdate(&b, &updates[i])
	}
	b.WriteString("</updates>\n")
	return b.Bytes()
}

func writeUpdate(b *bytes.Buffer, u *Update) {
	b.WriteString("  <update" + attr("from", u.From) + attr("status", u.Status) + attr("type", u.Type) + attr("version", u.Version) + ">\n")
	elem(b, 4, "id", u.ID)
	elem(b, 4, "title", u.Title)
	elem(b, 4, "severity", u.Severity)
	elem(b, 4, "release", u.Release)
	date(b, "issued", u.Issued)
	date(b, "updated", u.Updated)
	elem(b, 4, "reboot_suggested", u.Reboot)
	if len(u.References) > 0 {
		b.WriteString("    <references>\n")
		for _, r := range u.References {
			b.WriteString("      <reference" + attr("href", r.Href) + attr("id", r.ID) + attr("title", r.Title) + attr("type", r.Type) + "/>\n")
		}
		b.WriteString("    </references>\n")
	} else {
		b.WriteString("    <references/>\n")
	}
	elem(b, 4, "description", u.Description)
	elem(b, 4, "message", u.Message)
	if len(u.Packages) > 0 {
		b.WriteString("    <pkglist>\n      <collection>\n")
		for i := range u.Packages {
			writePackage(b, &u.Packages[i])
		}
		b.WriteString("      </collection>\n    </pkglist>\n")
	}
	elem(b, 4, "patchinforef", u.PatchInfoRef)
	elem(b, 4, "blocked_in_product", u.BlockedInProduct)
	b.WriteString("  </update>\n")
}

func writePackage(b *bytes.Buffer, p *Package) {
	b.WriteString("        <package" + attr("name", p.Name) + attr("epoch", p.Epoch) + attr("version", p.Version) +
		attr("release", p.Release) + attr("arch", p.Arch) + attr("src", p.Src) +
		attr("embargo_date", p.EmbargoDate) + attr("supportstatus", p.SupportState) + attr("superseded_by", p.SupersededBy) + ">\n")
	elem(b, 10, "filename", p.Filename)
	elem(b, 10, "reboot_suggested", p.Reboot)
	elem(b, 10, "restart_suggested", p.Restart)
	elem(b, 10, "relogin_suggested", p.Relogin)
	b.WriteString("        </package>\n")
}

func date(b *bytes.Buffer, name string, d *Date) {
	if d != nil {
		b.WriteString("    <" + name + attr("date", d.Date) + "/>\n")
	}
}

// elem writes a text element; empty text writes nothing (OBS leaves unset
// values out).
func elem(b *bytes.Buffer, indent int, name, text string) {
	if text == "" {
		return
	}
	b.WriteString(strings.Repeat(" ", indent) + "<" + name + ">" + escape(text, false) + "</" + name + ">\n")
}

func attr(name, value string) string {
	if value == "" {
		return ""
	}
	return " " + name + `="` + escape(value, true) + `"`
}

// escape quotes the XML special characters. Text keeps its newlines literal;
// attribute values encode whitespace controls. Characters XML 1.0 does not
// allow become U+FFFD.
func escape(s string, inAttr bool) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '&':
			b.WriteString("&amp;")
		case r == '<':
			b.WriteString("&lt;")
		case r == '>':
			b.WriteString("&gt;")
		case r == '"' && inAttr:
			b.WriteString("&quot;")
		case (r == '\n' || r == '\t' || r == '\r') && inAttr:
			fmt.Fprintf(&b, "&#%d;", r)
		case r == '\n' || r == '\t' || r == '\r' || validXMLRune(r):
			b.WriteRune(r)
		default:
			b.WriteRune(utf8.RuneError)
		}
	}
	return b.String()
}

func validXMLRune(r rune) bool {
	return r >= 0x20 && r <= 0xD7FF || r >= 0xE000 && r <= 0xFFFD && r != 0xFFFE || r >= 0x10000 && r <= 0x10FFFF
}

// ForPublish prepares updates for repodata like OBS createrepo_rpmmd: updates
// of type _internal are dropped, patchinforef and blocked_in_product are
// removed from every update, and embargo_date, supportstatus and
// superseded_by from every package. The input is not modified. embargo is the
// latest per-package embargo date normalised to "YYYY-MM-DD HH:MM", or "".
func ForPublish(in []Update) (out []Update, embargo string) {
	out = []Update{}
	for _, u := range in {
		if u.Type == TypeInternal {
			continue
		}
		u.PatchInfoRef, u.BlockedInProduct = "", ""
		pkgs := make([]Package, len(u.Packages))
		for i, p := range u.Packages {
			if t := normalizeEmbargo(p.EmbargoDate); t != "" && t > embargo {
				embargo = t
			}
			p.EmbargoDate, p.SupportState, p.SupersededBy = "", "", ""
			pkgs[i] = p
		}
		u.Packages = pkgs
		out = append(out, u)
	}
	return out, embargo
}

// normalizeEmbargo reads "Y-M-D[ H:M]" and zero pads it; "" when malformed.
func normalizeEmbargo(s string) string {
	var y, mo, d, h, mi int
	n, _ := fmt.Sscanf(s, "%d-%d-%d %d:%d", &y, &mo, &d, &h, &mi)
	if n < 3 {
		return ""
	}
	return fmt.Sprintf("%04d-%02d-%02d %02d:%02d", y, mo, d, h, mi)
}
