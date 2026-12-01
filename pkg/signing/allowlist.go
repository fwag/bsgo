package signing

import (
	"fmt"
	"os"
	"path"
	"sort"
	"strings"

	"github.com/openSUSE/bsgo/pkg/scheduler/buildrepo"
)

// The rsasign allow-list is the second half of the signing-oracle mitigation
// (plan 07, D3). The deny-list in SignCPIO rejects content that would be
// valid as another kind of signature, but a build is untrusted code and can
// always ask for raw signatures over bytes it chooses, so rsasign is only
// honoured for source packages that are expected to ask: kernels, kernel
// module packages, bootloaders and firmware updaters. Everything else is
// integrated as built (D7).
//
// The list is server configuration, not project data: it is a statement by
// the operator about which packages may obtain signatures of the project key,
// so it must not be editable by whoever can edit the project. It is a set of
// rules "<project pattern>=<package glob>,<package glob>..." set with
// `bsgo-server --rsasign-allow` (repeatable) or BSGO_RSASIGN_ALLOW (rules
// separated by ";"). Patterns use path.Match syntax ("*", "?", "[...]"; the
// colon of project names is an ordinary character). A package pattern is
// matched against the source package name and against the full unit name
// ("kernel-source:kernel-default"). A rule replaces the built-in rule of the
// same project pattern; a rule with no packages ("SUSE:SLFO:1.2=") disables
// rsasign for that pattern. Entries lists the effective rules for inspection
// (plan 07, P8).

// AllowEntry is one rule of the allow-list.
type AllowEntry struct {
	// Project is a path.Match pattern for project names.
	Project string `json:"project"`
	// Packages are path.Match patterns for source package or unit names.
	Packages []string `json:"packages"`
	// Source is "default" for built-in rules and "config" for rules from
	// --rsasign-allow.
	Source string `json:"source"`
}

// AllowList decides which units may use rsasign. The zero value allows
// nothing. It is immutable and safe for concurrent use.
type AllowList struct {
	entries []AllowEntry
}

// defaultRules are the built-in rules.
var defaultRules = []AllowEntry{
	{
		Project:  "SUSE:SLFO:1.2",
		Packages: []string{"kernel-*", "*-kmp-*", "grub2", "shim", "fwupd-efi"},
		Source:   "default",
	},
}

// DefaultAllowList returns the built-in allow-list.
func DefaultAllowList() *AllowList { return newAllowList(defaultRules) }

func newAllowList(entries []AllowEntry) *AllowList {
	out := make([]AllowEntry, 0, len(entries))
	for _, e := range entries {
		if len(e.Packages) == 0 {
			continue // a rule without packages allows nothing
		}
		e.Packages = append([]string(nil), e.Packages...)
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Project < out[j].Project })
	return &AllowList{entries: out}
}

// ParseAllowList returns the built-in rules overridden by rules, each
// "<project pattern>=<package glob>[,<package glob>...]". Rules may also be
// given as one string separated by ";".
func ParseAllowList(rules ...string) (*AllowList, error) {
	byProject := map[string]AllowEntry{}
	for _, e := range defaultRules {
		byProject[e.Project] = e
	}
	for _, rule := range splitRules(rules) {
		e, err := parseRule(rule)
		if err != nil {
			return nil, err
		}
		byProject[e.Project] = e
	}
	entries := make([]AllowEntry, 0, len(byProject))
	for _, e := range byProject {
		entries = append(entries, e)
	}
	return newAllowList(entries), nil
}

// AllowEnv is the environment variable that holds allow-list rules.
const AllowEnv = "BSGO_RSASIGN_ALLOW"

// ParseAllowListEnv returns the allow-list of a process: the built-in rules,
// then the rules of AllowEnv (separated by ";"), then flagRules (the repeated
// --rsasign-allow); a later rule replaces an earlier one for the same project
// pattern. bsgo-server and `bsgo admin rsasign-allow` both use it, so the CLI
// run with the server's environment shows what the server enforces.
func ParseAllowListEnv(flagRules ...string) (*AllowList, error) {
	var rules []string
	if env := os.Getenv(AllowEnv); env != "" {
		rules = append(rules, env)
	}
	return ParseAllowList(append(rules, flagRules...)...)
}

func splitRules(rules []string) []string {
	var out []string
	for _, r := range rules {
		for _, part := range strings.Split(r, ";") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

func parseRule(rule string) (AllowEntry, error) {
	project, pkgs, ok := strings.Cut(rule, "=")
	project = strings.TrimSpace(project)
	if !ok || project == "" {
		return AllowEntry{}, fmt.Errorf("invalid rsasign allow rule %q: want <project>=<package glob>[,<package glob>...]", rule)
	}
	if err := checkPattern(project); err != nil {
		return AllowEntry{}, fmt.Errorf("invalid project pattern in rsasign allow rule %q: %w", rule, err)
	}
	e := AllowEntry{Project: project, Source: "config"}
	for _, p := range strings.Split(pkgs, ",") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		if err := checkPattern(p); err != nil {
			return AllowEntry{}, fmt.Errorf("invalid package pattern in rsasign allow rule %q: %w", rule, err)
		}
		e.Packages = append(e.Packages, p)
	}
	return e, nil
}

func checkPattern(p string) error {
	if _, err := path.Match(p, ""); err != nil {
		return fmt.Errorf("pattern %q: %w", p, err)
	}
	return nil
}

// Allowed reports whether the unit of project ("pkg" or "pkg:flavor") may use
// rsasign.
func (a *AllowList) Allowed(project, unit string) bool {
	if a == nil {
		return false
	}
	pkg, _ := buildrepo.SplitUnit(unit)
	for _, e := range a.entries {
		if ok, _ := path.Match(e.Project, project); !ok {
			continue
		}
		for _, p := range e.Packages {
			if matchesAny(p, pkg, unit) {
				return true
			}
		}
	}
	return false
}

func matchesAny(pattern string, names ...string) bool {
	for _, n := range names {
		if ok, _ := path.Match(pattern, n); ok {
			return true
		}
	}
	return false
}

// Entries returns a copy of the effective rules, sorted by project pattern.
func (a *AllowList) Entries() []AllowEntry {
	if a == nil {
		return nil
	}
	out := make([]AllowEntry, len(a.entries))
	for i, e := range a.entries {
		e.Packages = append([]string(nil), e.Packages...)
		out[i] = e
	}
	return out
}
