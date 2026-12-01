package updateinfo_test

import (
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/updateinfo"
)

func sample() updateinfo.Update {
	return updateinfo.Update{
		From: "me", Status: "stable", Type: "security", Version: "1", ID: "7", Title: "t <&> \"q\"", Severity: "low",
		Release: "R", Issued: &updateinfo.Date{Date: "1"},
		References:   []updateinfo.Reference{{Href: "https://x/?a=1&b=2", ID: "CVE-1", Title: "multi\nline \"title\"", Type: "cve"}},
		Description:  "line1\nline2 <b> & more\n",
		Packages:     []updateinfo.Package{{Name: "p", Epoch: "0", Version: "1", Release: "2", Arch: "noarch", Src: "noarch/p.rpm", EmbargoDate: "2026-1-2 3:4", SupportState: "l3", SupersededBy: "q", Filename: "p.rpm", Reboot: "True"}},
		PatchInfoRef: "prj/pi", BlockedInProduct: "yes",
	}
}

func TestMarshalRoundTrip(t *testing.T) {
	data := updateinfo.Marshal([]updateinfo.Update{sample()})
	got, err := updateinfo.Unmarshal(data)
	if err != nil {
		t.Fatalf("%v\n%s", err, data)
	}
	want := sample()
	if len(got) != 1 || got[0].Title != want.Title || got[0].Description != want.Description ||
		got[0].References[0] != want.References[0] || got[0].Packages[0] != want.Packages[0] ||
		got[0].PatchInfoRef != "prj/pi" || got[0].Issued.Date != "1" {
		t.Errorf("round trip lost data:\n%s\n%+v", data, got)
	}
	if !strings.Contains(string(data), "line1\nline2 &lt;b&gt; &amp; more\n</description>") {
		t.Errorf("text must keep literal newlines and escape markup:\n%s", data)
	}
	if !strings.Contains(string(data), `title="multi&#10;line &quot;title&quot;"`) {
		t.Errorf("attributes must escape newline and quote:\n%s", data)
	}
}

func TestMarshalEmpty(t *testing.T) {
	want := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<updates/>\n"
	if got := string(updateinfo.Marshal(nil)); got != want {
		t.Errorf("got %q", got)
	}
}

func TestMarshalReplacesInvalidCharacters(t *testing.T) {
	u := updateinfo.Update{ID: "1", Title: "a\x01b"}
	if _, err := updateinfo.Unmarshal(updateinfo.Marshal([]updateinfo.Update{u})); err != nil {
		t.Errorf("control characters must not break the document: %v", err)
	}
}

func TestForPublish(t *testing.T) {
	internal := sample()
	internal.Type = updateinfo.TypeInternal
	late := sample()
	late.ID = "8"
	late.Packages = []updateinfo.Package{{Name: "q", EmbargoDate: "2026-02-03"}}
	in := []updateinfo.Update{sample(), internal, late}
	out, embargo := updateinfo.ForPublish(in)
	if len(out) != 2 || out[0].ID != "7" || out[1].ID != "8" {
		t.Fatalf("out %+v", out)
	}
	if embargo != "2026-02-03 00:00" {
		t.Errorf("embargo %q, want the latest, normalised", embargo)
	}
	p := out[0].Packages[0]
	if out[0].PatchInfoRef != "" || out[0].BlockedInProduct != "" || p.EmbargoDate != "" || p.SupportState != "" || p.SupersededBy != "" {
		t.Errorf("internal fields left: %+v %+v", out[0], p)
	}
	if in[0].PatchInfoRef == "" || in[0].Packages[0].EmbargoDate == "" {
		t.Error("the input must not be modified")
	}
	if none, e := updateinfo.ForPublish(nil); len(none) != 0 || e != "" || none == nil {
		t.Errorf("empty input: %v %q", none, e)
	}
}

func TestUnmarshalError(t *testing.T) {
	if _, err := updateinfo.Unmarshal([]byte("<updates>")); err == nil {
		t.Error("truncated document must fail")
	}
}
