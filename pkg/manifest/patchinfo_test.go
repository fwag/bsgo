package manifest_test

import (
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/pkg/manifest"
	"gopkg.in/yaml.v3"
)

func TestPatchinfoBlock(t *testing.T) {
	const head = "schema_version: v1\npackage: {name: patchinfo.1}\nsource: {git: \"https://example/p.git\"%s}\nbuild: {enabled: true}\n"
	tests := []struct {
		name, doc, wantErr string
	}{
		{"valid", head + "patchinfo: {tree: abc, path: patchinfo.1, xml: \"<patchinfo/>\"}\n", ""},
		{"no patchinfo", head, ""},
		{"missing tree", head + "patchinfo: {path: patchinfo.1, xml: x}\n", "needs tree, path and xml"},
		{"missing path", head + "patchinfo: {tree: abc, xml: x}\n", "needs tree, path and xml"},
		{"missing xml", head + "patchinfo: {tree: abc, path: p}\n", "needs tree, path and xml"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := manifest.ParsePackage([]byte(strings.Replace(tc.doc, "%s", "", 1)))
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("error %v, want %q", err, tc.wantErr)
			}
		})
	}
	t.Run("commit excluded", func(t *testing.T) {
		doc := strings.Replace(head, "%s", ", commit: abc", 1) + "patchinfo: {tree: abc, path: p, xml: x}\n"
		if _, err := manifest.ParsePackage([]byte(doc)); err == nil || !strings.Contains(err.Error(), "source.commit") {
			t.Errorf("error %v", err)
		}
	})
}

func TestPatchinfoRoundTrip(t *testing.T) {
	in := &manifest.PackageManifest{
		SchemaVersion: "v1", Package: manifest.PackageInfo{Name: "patchinfo.1"},
		Source:    manifest.PackageSource{Git: "https://example/p.git"},
		Build:     manifest.PackageBuild{Enabled: true},
		Patchinfo: &manifest.Patchinfo{Tree: "abc", Path: "patchinfo.1", XML: "<patchinfo incident=\"1\">\n</patchinfo>"},
	}
	data, err := yaml.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := manifest.ParsePackage(data)
	if err != nil || out.Patchinfo == nil || *out.Patchinfo != *in.Patchinfo {
		t.Errorf("round trip: %+v %v", out, err)
	}
}
