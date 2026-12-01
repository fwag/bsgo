package patchinfo

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/openSUSE/bsgo/pkg/updateinfo"
)

// Tracker is the part of an OBS issue tracker an update needs: the reference
// type ("kind") and the URL template, with @@@ standing for the issue id.
type Tracker struct {
	Kind    string `json:"kind"`
	ShowURL string `json:"show_url"`
}

// DefaultTrackers are the issue trackers of a SUSE instance. OBS reads them
// from the source server (/issue_trackers); until an instance file exists
// these built-in values apply. cve and bnc follow the SUSE update metadata,
// the others the OBS seeds.
func DefaultTrackers() map[string]Tracker {
	return map[string]Tracker{
		"cve":  {Kind: "cve", ShowURL: "https://www.suse.com/security/cve/CVE-@@@.html"},
		"bnc":  {Kind: "bugzilla", ShowURL: "https://bugzilla.suse.com/show_bug.cgi?id=@@@"},
		"jsc":  {Kind: "jira", ShowURL: "https://jira.suse.com/browse/@@@"},
		"ijsc": {Kind: "jira", ShowURL: "https://jira.suse.com/browse/@@@"},
		"fate": {Kind: "fate", ShowURL: "https://features.opensuse.org/@@@"},
	}
}

// Binary is one RPM listed in the update.
type Binary struct {
	Name     string
	Epoch    string
	Version  string
	Release  string
	Arch     string
	Filename string
}

// Params are the build inputs of an update that do not come from the
// patchinfo.
type Params struct {
	// Project, Repo and Package identify the patchinfo unit.
	Project, Repo, Package string
	// Issued is the build time (D5: OBS uses the time of the build).
	Issued time.Time
	// Trackers maps tracker names to their URLs; nil selects DefaultTrackers.
	Trackers map[string]Tracker
}

var separators = regexp.MustCompile(`[_:]+`)

// ReleaseName is the update's release element like Patchinfo.pm guesses it:
// the project for the standard repository, else the repository, with a
// trailing _standard removed and runs of _ and : turned into a space.
func ReleaseName(project, repo string) string {
	r := repo
	if repo == "standard" {
		r = project
	}
	r = strings.TrimSuffix(r, "_standard")
	return separators.ReplaceAllString(r, " ")
}

// updateID is the id of an update: the incident number, or for an unnumbered
// patchinfo "<project>::<package>" with ":" turned into "_", cut in the middle
// to 100 characters (Patchinfo.pm).
func updateID(p *Patchinfo, par Params) string {
	if p.Incident != "" {
		return p.Incident
	}
	id := strings.ReplaceAll(par.Project+"::"+par.Package, ":", "_")
	if len(id) > 100 {
		id = id[:48] + "..." + id[len(id)-49:]
	}
	return id
}

// Update builds the <update> OBS writes for a patchinfo and its binaries
// (BSSched/BuildJob/Patchinfo.pm build). A no_updateinfo patchinfo has no
// update; see Render.
func Update(p *Patchinfo, bins []Binary, par Params) updateinfo.Update {
	trackers := par.Trackers
	if trackers == nil {
		trackers = DefaultTrackers()
	}
	u := updateinfo.Update{
		From: p.Packager, Status: "stable", Type: p.Category, Version: "1",
		ID: updateID(p, par), Title: p.Summary, Severity: p.Rating,
		Release:    ReleaseName(par.Project, par.Repo),
		Issued:     &updateinfo.Date{Date: strconv.FormatInt(par.Issued.Unix(), 10)},
		References: references(p.Issues, trackers), Description: p.Description, Message: p.Message,
		Packages:     packages(p, bins),
		PatchInfoRef: par.Project + "/" + par.Package,
	}
	if p.Retracted != nil {
		u.Status = "retracted"
	}
	if p.Version != "" {
		u.Version = p.Version
	}
	if p.BlockedInProduct != nil && *p.BlockedInProduct != "" {
		u.BlockedInProduct = *p.BlockedInProduct
	}
	return u
}

// Render is the updateinfo.xml of a patchinfo build: one update, or an empty
// <updates/> for category no_updateinfo, on purpose like OBS ("binaries are
// updates only").
func Render(p *Patchinfo, bins []Binary, par Params) []byte {
	if p.Category == "no_updateinfo" {
		return updateinfo.Marshal(nil)
	}
	return updateinfo.Marshal([]updateinfo.Update{Update(p, bins, par)})
}

func packages(p *Patchinfo, bins []Binary) []updateinfo.Package {
	out := make([]updateinfo.Package, 0, len(bins))
	for _, b := range bins {
		pkg := updateinfo.Package{
			Name: b.Name, Epoch: epochOrZero(b.Epoch), Version: b.Version, Release: b.Release, Arch: b.Arch,
			Src: b.Arch + "/" + b.Filename, Filename: b.Filename,
		}
		if p.EmbargoDate != nil {
			pkg.EmbargoDate = *p.EmbargoDate
		}
		if p.RebootNeeded != nil {
			pkg.Reboot = "True"
		}
		if p.ReloginNeeded != nil {
			pkg.Relogin = "True"
		}
		if p.ZyppRestartNeeded != nil {
			pkg.Restart = "True"
		}
		out = append(out, pkg)
	}
	return out
}

func epochOrZero(e string) string {
	if e == "" {
		return "0"
	}
	return e
}

// references turns the issues into references. Unknown trackers and issues
// without an id are dropped, cve ids are normalised, and the title falls back
// to the URL (Patchinfo.pm).
func references(issues []Issue, trackers map[string]Tracker) []updateinfo.Reference {
	var out []updateinfo.Reference
	for _, is := range issues {
		t, ok := trackers[is.Tracker]
		if !ok || is.ID == "" {
			continue
		}
		trackerID, refID := is.ID, is.ID
		if is.Tracker == "cve" {
			trackerID = trimCVE(is.ID)
			refID = "CVE-" + trackerID
		}
		url := strings.ReplaceAll(t.ShowURL, "@@@", trackerID)
		title := is.Title
		if title == "" {
			title = url
		}
		out = append(out, updateinfo.Reference{Href: url, ID: refID, Title: title, Type: t.Kind})
	}
	return out
}

func trimCVE(id string) string {
	if len(id) >= 4 && strings.EqualFold(id[:4], "cve-") {
		return id[4:]
	}
	return id
}
