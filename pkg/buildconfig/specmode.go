package buildconfig

import "strings"

// SpecOptions are the per-parse inputs of Build::Rpm::parse that OBS stores
// in the config hash before parsing a recipe (bs_srcserver sets buildflavor
// and obspackage).
type SpecOptions struct {
	// BuildFlavor replaces @BUILD_FLAVOR@ in non-skipped lines.
	BuildFlavor string
	// ObsPackage replaces @OBS_PACKAGE@; empty leaves the placeholder alone.
	ObsPackage string
	// Include is the includecallback of Build::Rpm: it returns the content
	// of the file named by the argument of %include or %load (the caller
	// applies the path stripping and size rules of the source server), or
	// false when the file is unavailable. Nil disables both.
	Include func(name string) (string, bool)
}

// SpecScope gives a WalkSpec visitor access to the live rpm macro table.
type SpecScope struct {
	eng *macroEngine
}

// Macro returns the body of macro name, or "" when it is not defined.
func (s *SpecScope) Macro(name string) string { return s.eng.macros[name] }

// SetMacro defines a plain (non-parametric) macro.
func (s *SpecScope) SetMacro(name, body string) {
	delete(s.eng.args, name)
	s.eng.macros[name] = body
}

// WalkSpec runs the generic part of Build::Rpm::parse over a recipe: macro
// expansion with the macros of cfg, %if/%ifarch/%ifos conditionals and
// @BUILD_FLAVOR@ substitution. visit is called, in order, for every line that
// is not skipped by a conditional (after expansion); it may update macros
// through the scope. The returned warnings are the diagnostics Perl prints to
// stderr, such as "cannot expand %(...)".
func WalkSpec(cfg *Config, content string, opt SpecOptions, visit func(line string, scope *SpecScope)) []string {
	st := &parseState{file: "", lineno: 0}
	var warnings []string
	warn := func(msg string) {
		st.warn(msg)
		warnings = append(warnings, st.parseError)
		st.parseError = ""
	}
	eng := newMacroEngine(cfg.Macros, warn)
	scope := &SpecScope{eng: eng}
	if opt.Include != nil {
		eng.load = loadMacros(eng, opt.Include)
	}
	lines := splitLines(content)
	src := make([]inputLine, len(lines))
	for i, l := range lines {
		src[i] = inputLine{text: l}
	}
	p := &specParser{
		st: st, eng: eng, flavor: opt.BuildFlavor, obsPackage: opt.ObsPackage,
		visit: func(line string) { visit(line, scope) }, includer: opt.Include,
	}
	p.run(src)
	return warnings
}

// loadMacros ports the %load macro: the file is read through the include
// callback and its lines are defined as macros (add_macros followed by
// initmacros): a line starting with % is a %define, a trailing backslash
// continues the macro on the next line, any other line is ignored.
func loadMacros(eng *macroEngine, include func(string) (string, bool)) func(string) {
	return func(name string) {
		data, ok := include(name)
		if !ok {
			return
		}
		var defs []string
		for _, rm := range splitRe(newlineRe, data) {
			switch {
			case len(defs) > 0 && strings.HasSuffix(defs[len(defs)-1], "\\"):
				prev := defs[len(defs)-1]
				defs[len(defs)-1] = prev[:len(prev)-1] + "\n" + rm
			case !strings.HasPrefix(rm, "%"):
				defs = append(defs, rm)
			default:
				defs = append(defs, "%define "+rm[1:])
			}
		}
		eng.applyDefs(defs)
	}
}
