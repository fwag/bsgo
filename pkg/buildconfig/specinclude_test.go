package buildconfig

import (
	"reflect"
	"strings"
	"testing"
)

func walkLines(t *testing.T, spec string, include func(string) (string, bool)) (lines, warnings []string) {
	t.Helper()
	cfg := mustParse(t, "", "x86_64")
	warnings = WalkSpec(cfg, spec, SpecOptions{Include: include}, func(line string, _ *SpecScope) {
		if line != "" {
			lines = append(lines, line)
		}
	})
	return lines, warnings
}

func mapInclude(files map[string]string, asked *[]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		if asked != nil {
			*asked = append(*asked, name)
		}
		d, ok := files[name]
		return d, ok
	}
}

func TestWalkSpecInclude(t *testing.T) {
	deep := map[string]string{}
	for i := 0; i < 12; i++ {
		deep["f"+string(rune('a'+i))] = "%include f" + string(rune('b'+i)) + "\nLine" + string(rune('a'+i))
	}
	tests := []struct {
		name  string
		spec  string
		files map[string]string
		want  []string
		warn  string
	}{
		{
			name:  "bcond from included file drives later if",
			spec:  "%include common.inc\n%if 0%{with spice}\nBuildRequires: spice\n%endif\n",
			files: map[string]string{"common.inc": "%bcond_without spice\n"},
			want:  []string{"%include common.inc", "BuildRequires: spice"},
		},
		{
			name:  "included lines come before the rest, in order",
			spec:  "A: 1\n%include i\nZ: 9\n",
			files: map[string]string{"i": "B: 2\nC: 3\n"},
			want:  []string{"A: 1", "%include i", "B: 2", "C: 3", "Z: 9"},
		},
		{
			name:  "argument is macro expanded",
			spec:  "%define inc common.inc\n%include %{inc}\n",
			files: map[string]string{"common.inc": "X: y\n"},
			want:  []string{"%include common.inc", "X: y"},
		},
		{
			name: "missing file is ignored silently",
			spec: "%include nope.inc\nName: a\n",
			want: []string{"%include nope.inc", "Name: a"},
		},
		{
			name:  "content 0 is ignored",
			spec:  "%include z\nName: a\n",
			files: map[string]string{"z": "0"},
			want:  []string{"%include z", "Name: a"},
		},
		{
			name:  "include in skipped branch is not read",
			spec:  "%if 0\n%include i\n%endif\n",
			files: map[string]string{"i": "X: y\n"},
		},
		{
			name:  "nesting limit warns",
			spec:  "%include fa\n",
			files: deep,
			warn:  "%include statment level too high, ignored",
		},
		{
			name:  "counter resets once the queue drains",
			spec:  "%include i\n%include i\n",
			files: map[string]string{"i": "Q: 1\n"},
			want:  []string{"%include i", "Q: 1", "%include i", "Q: 1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, warns := walkLines(t, tt.spec, mapInclude(tt.files, nil))
			if tt.want != nil && !reflect.DeepEqual(got, tt.want) && tt.warn == "" {
				t.Errorf("lines\n got %q\nwant %q", got, tt.want)
			}
			if tt.warn == "" && len(warns) != 0 {
				t.Errorf("unexpected warnings %q", warns)
			}
			if tt.warn != "" && (len(warns) != 1 || !strings.Contains(warns[0], tt.warn)) {
				t.Errorf("warnings %q, want %q", warns, tt.warn)
			}
		})
	}
}

func TestWalkSpecIncludeDepthLimit(t *testing.T) {
	files := map[string]string{}
	for i := 0; i < 12; i++ {
		files[string(rune('a'+i))] = "%include " + string(rune('b'+i)) + "\nL" + string(rune('a'+i))
	}
	var asked []string
	_, warns := walkLines(t, "%include a\n", mapInclude(files, &asked))
	if len(asked) != 10 {
		t.Errorf("include callback called %d times, want 10: %q", len(asked), asked)
	}
	if len(warns) != 1 {
		t.Errorf("warnings %q", warns)
	}
}

func TestWalkSpecNoCallbackLeavesInclude(t *testing.T) {
	got, warns := walkLines(t, "%include x\nName: a\n", nil)
	if !reflect.DeepEqual(got, []string{"%include x", "Name: a"}) || len(warns) != 0 {
		t.Errorf("got %q warns %q", got, warns)
	}
}

func TestWalkSpecLoadMacro(t *testing.T) {
	files := map[string]string{
		"m.inc": "%foo bar\n%multi a\\\nb\n%par(x) <%1>\nignored line\n",
	}
	tests := []struct {
		name string
		spec string
		want []string
	}{
		{"defines macros", "%load m.inc\nV: %foo\n", []string{"V: bar"}},
		{"multi line body", "%load m.inc\nV: %multi\n", []string{"V: a", "b"}},
		{"parametric", "%load m.inc\nV: %par q\n", []string{"V: <q>"}},
		{"missing file defines nothing", "%load missing\nV: %{?foo:set}\n", []string{"V: "}},
		{"braced", "%{load:m.inc}\nV: %foo\n", []string{"V: bar"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, warns := walkLines(t, tt.spec, mapInclude(files, nil))
			if len(warns) != 0 {
				t.Errorf("warnings %q", warns)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %q want %q", got, tt.want)
			}
		})
	}
	_, warns := walkLines(t, "%load m.inc\n", nil)
	if len(warns) != 1 || !strings.Contains(warns[0], "unsupported builtin macro %load") {
		t.Errorf("without callback: %q", warns)
	}
}
