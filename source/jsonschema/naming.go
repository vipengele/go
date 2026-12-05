package jsonschema

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// nameDefs gives every def its name in $defs. A def is named by its type name,
// a generic instantiation by its base name and its arguments' def names
// (Page[Item]). Defs that would share a name are each prefixed with their
// package name, and generation fails when that still leaves two with one name.
func nameDefs(defs []*def) error {
	n := namer{byType: map[string]*def{}, qualified: map[*def]bool{}}
	for _, d := range defs {
		n.byType[d.typ.PkgPath()+"."+d.typ.Name()] = d
	}
	// A def's name depends on the names of its type arguments, which hold fewer
	// brackets, so each nesting level is settled before the next is named.
	depth := func(d *def) int { return strings.Count(d.typ.Name(), "[") }
	maxDepth := 0
	for _, d := range defs {
		maxDepth = max(maxDepth, depth(d))
	}
	for level := 0; level <= maxDepth; level++ {
		names, err := n.nameAll(defs)
		if err != nil {
			return err
		}
		groups := map[string][]*def{}
		for _, d := range defs {
			if depth(d) == level {
				groups[names[d]] = append(groups[names[d]], d)
			}
		}
		for _, g := range groups {
			if len(g) > 1 {
				for _, d := range g {
					n.qualified[d] = true
				}
			}
		}
	}
	names, err := n.nameAll(defs)
	if err != nil {
		return err
	}
	owner := map[string]*def{}
	for _, d := range defs {
		if first, ok := owner[names[d]]; ok {
			return &Error{Type: d.typ, Reason: fmt.Sprintf(
				"the def name %q is shared by %s.%s and %s.%s",
				names[d], first.typ.PkgPath(), first.typ.Name(), d.typ.PkgPath(), d.typ.Name())}
		}
		owner[names[d]] = d
	}
	for _, d := range defs {
		d.name = names[d]
	}
	return nil
}

func (n namer) nameAll(defs []*def) (map[*def]string, error) {
	names := map[*def]string{}
	for _, d := range defs {
		name, err := n.name(d, names, map[*def]bool{})
		if err != nil {
			return nil, err
		}
		names[d] = name
	}
	return names, nil
}

type namer struct {
	byType    map[string]*def
	qualified map[*def]bool
}

// name returns the name of d under the current set of qualified defs.
func (n namer) name(d *def, names map[*def]string, active map[*def]bool) (string, error) {
	if s, ok := names[d]; ok {
		return s, nil
	}
	typeName := d.typ.Name()
	base, args, generic := strings.Cut(typeName, "[")
	if generic {
		if active[d] {
			return base, nil
		}
		active[d] = true
		defer delete(active, d)
		p := parser{s: strings.TrimSuffix(args, "]"), n: n, names: names, active: active}
		rendered, err := p.list()
		if err != nil {
			return "", &Error{Type: d.typ, Path: d.path, Reason: "its type arguments cannot be named: " + err.Error()}
		}
		base += "[" + rendered + "]"
	}
	if n.qualified[d] {
		return packageName(d.typ.PkgPath()) + "." + base, nil
	}
	return base, nil
}

var majorSuffix = regexp.MustCompile(`^v[0-9]+$`)

// packageName approximates a package's name by the last element of its import
// path, skipping a major version suffix.
func packageName(importPath string) string {
	elems := strings.Split(importPath, "/")
	last := elems[len(elems)-1]
	if len(elems) > 1 && majorSuffix.MatchString(last) {
		last = elems[len(elems)-2]
	}
	return last
}

// parser rewrites the type arguments of a generic instantiation as reflect
// spells them (import paths included) into def names.
type parser struct {
	s      string
	i      int
	n      namer
	names  map[*def]string
	active map[*def]bool
}

func (p *parser) list() (string, error) {
	var parts []string
	for {
		t, err := p.typ()
		if err != nil {
			return "", err
		}
		parts = append(parts, t)
		if p.i >= len(p.s) {
			return strings.Join(parts, ","), nil
		}
		if p.s[p.i] != ',' {
			return "", fmt.Errorf("unexpected %q in %q", p.s[p.i], p.s)
		}
		p.i++
	}
}

func (p *parser) typ() (string, error) {
	rest := p.s[p.i:]
	switch {
	case strings.HasPrefix(rest, "*"):
		p.i++
		return p.wrap("*")
	case strings.HasPrefix(rest, "[]"):
		p.i += 2
		return p.wrap("[]")
	case strings.HasPrefix(rest, "["):
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			return "", fmt.Errorf("unterminated array length in %q", p.s)
		}
		prefix := rest[:end+1]
		p.i += end + 1
		return p.wrap(prefix)
	case strings.HasPrefix(rest, "map["):
		p.i += len("map[")
		key, err := p.typ()
		if err != nil {
			return "", err
		}
		if p.i >= len(p.s) || p.s[p.i] != ']' {
			return "", fmt.Errorf("unterminated map key in %q", p.s)
		}
		p.i++
		return p.wrap("map[" + key + "]")
	case strings.HasPrefix(rest, "interface {}"):
		p.i += len("interface {}")
		return "any", nil
	}
	start := p.i
	for p.i < len(p.s) && !strings.ContainsRune("[],", rune(p.s[p.i])) {
		p.i++
	}
	word := p.s[start:p.i]
	if word == "" || strings.ContainsAny(word, " {}()") {
		return "", fmt.Errorf("unsupported type %q", p.s[start:])
	}
	if p.i < len(p.s) && p.s[p.i] == '[' {
		depth := 0
		for ; p.i < len(p.s); p.i++ {
			if p.s[p.i] == '[' {
				depth++
			} else if p.s[p.i] == ']' {
				depth--
				if depth == 0 {
					p.i++
					break
				}
			}
		}
	}
	raw := p.s[start:p.i]
	if !strings.Contains(word, ".") {
		return word, nil
	}
	if d, ok := p.n.byType[raw]; ok {
		return p.n.name(d, p.names, p.active)
	}
	return unqualified(raw), nil
}

// wrap parses the type after a prefix and returns the two joined.
func (p *parser) wrap(prefix string) (string, error) {
	t, err := p.typ()
	if err != nil {
		return "", err
	}
	return prefix + t, nil
}

// unqualified names a type that is not a def by its own name without its
// import path.
func unqualified(raw string) string {
	base, args, generic := strings.Cut(raw, "[")
	name := path.Base(base)
	name = name[strings.LastIndex(name, ".")+1:]
	if !generic {
		return name
	}
	sub := parser{s: strings.TrimSuffix(args, "]")}
	rendered, err := sub.list()
	if err != nil {
		return name
	}
	return name + "[" + rendered + "]"
}
