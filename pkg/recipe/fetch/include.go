package fetch

import (
	"context"
	"regexp"
	"strings"

	"github.com/openSUSE/bsgo/pkg/recipe/internal/gitrepo"
)

// includeFileMax is the largest file %include and %load can read
// (bs_srcserver rpm_includecallback); larger blobs are never fetched.
const includeFileMax = 100000

var (
	// includeUseRe finds the statements that read other package files.
	includeUseRe = regexp.MustCompile(`(?m)^\s*%include\s+(\S.*?)\s*$|%\{?load:?\s*([^\s}]+)`)
	// archiveRe names files that are big and can never be include files; they
	// are skipped when an include argument cannot be resolved statically,
	// because the blob size of a blobless clone is unknown.
	archiveRe = regexp.MustCompile(`(?i)\.(?:tar(?:\.\w+)?|tgz|tbz2?|txz|zip|rpm|jar|gz|bz2|xz|zst|lz|7z|gem|crate|oci|png|jpe?g|gif|ico|bin|iso|qcow2|pdf|whl|egg|so|a)$`)
)

// includeWants returns the base names of the files named by the %include and
// %load arguments in text, and whether one of them depends on a macro and so
// cannot be resolved without expanding it.
func includeWants(text string) (names []string, dynamic bool) {
	for _, m := range includeUseRe.FindAllStringSubmatch(text, -1) {
		arg := m[1] + m[2]
		if i := strings.LastIndexByte(arg, '/'); i >= 0 {
			arg = arg[i+1:]
		}
		if arg == "" || strings.Contains(arg, "%") {
			dynamic = true
			continue
		}
		names = append(names, arg)
	}
	return names, dynamic
}

// readIncludes extends files with the package files that the recipes pull in
// through %include and %load, since the build service parses them as part of
// the recipe. The scan repeats for the files read, which may include more.
func readIncludes(ctx context.Context, g *gitrepo.Repo, ents []gitrepo.TreeEntry, files Files) (Files, error) {
	_, hasService := files["_service"]
	scanned, tried := map[string]bool{}, map[string]bool{}
	for {
		want, dynamic := scanWants(files, scanned)
		var pick []string
		for _, e := range ents {
			if _, have := files[e.Name]; have || tried[e.Name] || e.Size > includeFileMax {
				continue
			}
			if wanted(e.Name, want, hasService) || dynamic && !archiveRe.MatchString(e.Name) {
				pick = append(pick, e.Name)
				tried[e.Name] = true
			}
		}
		if len(pick) == 0 {
			return files, nil
		}
		if err := readPicked(ctx, g, pick, files); err != nil {
			return nil, err
		}
	}
}

// readPicked reads the named top-level files into files, dropping those over
// the include size limit.
func readPicked(ctx context.Context, g *gitrepo.Repo, names []string, files Files) error {
	specs := make([]string, len(names))
	for i, n := range names {
		specs[i] = gitrepo.CommitRef + ":" + n
	}
	data, err := g.ReadObjects(ctx, specs)
	if err != nil {
		return err
	}
	for i, n := range names {
		if len(data[i]) <= includeFileMax {
			files[n] = data[i]
		}
	}
	return nil
}

// scanWants collects the include names of the files not scanned yet.
func scanWants(files Files, scanned map[string]bool) (want []string, dynamic bool) {
	for n, data := range files {
		if scanned[n] || !scannable(n) {
			continue
		}
		scanned[n] = true
		names, dyn := includeWants(string(data))
		want = append(want, names...)
		dynamic = dynamic || dyn
	}
	return want, dynamic
}

// scannable reports whether a file is searched for include statements.
func scannable(name string) bool {
	return strings.HasSuffix(name, ".spec") || !recipeNameRe.MatchString(name) && !archiveRe.MatchString(name)
}

// wanted reports whether file name satisfies one wanted include name, either
// directly or as "_service:<svc>:<name>" of a package with a _service file.
func wanted(name string, want []string, hasService bool) bool {
	for _, w := range want {
		if name == w {
			return true
		}
		if hasService && strings.HasPrefix(name, "_service:") && strings.HasSuffix(name, ":"+w) {
			return true
		}
	}
	return false
}
