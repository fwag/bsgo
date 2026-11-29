package recipe

import (
	"regexp"
	"sort"
	"strings"
)

// MaxIncludeSize is the largest file the source server hands to %include and
// %load (rpm_includecallback in bs_srcserver).
const MaxIncludeSize = 100000

var serviceFileRe = regexp.MustCompile(`(?s)^_service:.*:(.*?)$`)

// FileIncluder returns the includecallback of bs_srcserver
// (rpm_includecallback) over the files of one package: the argument is
// reduced to its base name, "_service:<svc>:<name>" files stand in for
// <name> when the package has a _service file, and files larger than
// MaxIncludeSize are not available.
func FileIncluder(files map[string][]byte) func(name string) (string, bool) {
	return func(name string) (string, bool) {
		if i := strings.LastIndexByte(name, '/'); i >= 0 {
			name = name[i+1:]
		}
		fn, ok := includeNames(files, name)[name]
		if !ok {
			return "", false
		}
		data := files[fn]
		if len(data) > MaxIncludeSize {
			return "", false
		}
		return string(data), true
	}
}

// includeNames maps names to the file holding them: every file under its own
// name, except that with a _service file present "_service:<svc>:<name>"
// answers to <name> instead.
func includeNames(files map[string][]byte, name string) map[string]string {
	actual := make(map[string]string, len(files))
	names := make([]string, 0, len(files))
	for n := range files {
		actual[n] = n
		names = append(names, n)
	}
	if _, ok := files[ServiceFile]; !ok || name == ServiceFile {
		return actual
	}
	sort.Strings(names)
	for _, n := range names {
		if _, ok := actual[n]; !ok {
			continue
		}
		if m := serviceFileRe.FindStringSubmatch(n); m != nil {
			actual[m[1]] = n
			delete(actual, n)
		}
	}
	return actual
}
