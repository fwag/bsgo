package v1

import (
	"reflect"
	"strings"
	"testing"
)

func TestValidateGenBuildReqs(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr bool
	}{
		{"empty", "", false},
		{"rich dependencies", "(cmake(x) or pkgconfig(x) >= 1.0)\npython3dist(a)\n", false},
		{"tab", "a\tb\n", true},
		{"nul", "a\x00", true},
		{"utf8", "café\n", true},
		{"at the limit", strings.Repeat("a", MaxGenBuildReqsSize), false},
		{"over the limit", strings.Repeat("a", MaxGenBuildReqsSize+1), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateGenBuildReqs(tc.content); (err != nil) != tc.wantErr {
				t.Errorf("err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestParseGenBuildReqs(t *testing.T) {
	tests := []struct {
		content string
		want    []string
	}{
		{"", nil},
		{"\n\n", nil},
		{"a\nb >= 1\n", []string{"a", "b >= 1"}},
		{"a\n\nb", []string{"a", "b"}},
	}
	for _, tc := range tests {
		if got := ParseGenBuildReqs(tc.content); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("ParseGenBuildReqs(%q) = %v, want %v", tc.content, got, tc.want)
		}
	}
}

func TestGenBuildReqsDigestDiffers(t *testing.T) {
	if GenBuildReqsDigest("") == "" || GenBuildReqsDigest("a") == GenBuildReqsDigest("b") {
		t.Error("digest must be non-empty even for empty content and differ per content")
	}
}
