package jsonschema

import (
	"reflect"
	"sort"
	"strings"
	"unicode"
)

// field is one JSON property of a struct, after encoding/json's rules for
// naming, flattening and dominance.
type field struct {
	name  string
	index []int
	// goPath holds the Go field names from the struct to the field, embedded
	// structs included.
	goPath []string
	typ    reflect.Type
	tagged bool
	// viaPointer reports that the field is promoted through an embedded
	// pointer, which omits it whenever the pointer is nil.
	viaPointer bool
	omitEmpty  bool
	omitZero   bool
	// optionErr is the reason the field's json tag is refused, or empty.
	optionErr string
}

// structFields returns the properties encoding/json writes for struct type
// t, in the order it writes them. It follows encoding/json's typeFields: it
// walks embedded structs breadth first, drops fields hidden by a shallower or
// a tagged field of the same name, and drops a name that stays ambiguous.
func structFields(t reflect.Type) []field {
	current := []field{}
	next := []field{{typ: t}}
	var count, nextCount map[reflect.Type]int
	visited := map[reflect.Type]bool{}
	var fields []field

	for len(next) > 0 {
		current, next = next, current[:0]
		count, nextCount = nextCount, map[reflect.Type]int{}

		for _, f := range current {
			if visited[f.typ] {
				continue
			}
			visited[f.typ] = true

			for i := 0; i < f.typ.NumField(); i++ {
				sf := f.typ.Field(i)
				if sf.Anonymous {
					et := sf.Type
					if et.Kind() == reflect.Pointer {
						et = et.Elem()
					}
					if !sf.IsExported() && et.Kind() != reflect.Struct {
						continue
					}
				} else if !sf.IsExported() {
					continue
				}
				tag := sf.Tag.Get("json")
				if tag == "-" {
					continue
				}
				name, opts, _ := strings.Cut(tag, ",")
				if !validTagName(name) {
					name = ""
				}
				index := append(append([]int(nil), f.index...), i)
				goPath := append(append([]string(nil), f.goPath...), sf.Name)

				ft := sf.Type
				if ft.Name() == "" && ft.Kind() == reflect.Pointer {
					ft = ft.Elem()
				}
				viaPointer := f.viaPointer || (sf.Anonymous && sf.Type.Kind() == reflect.Pointer)

				if name != "" || !sf.Anonymous || ft.Kind() != reflect.Struct {
					tagged := name != ""
					if name == "" {
						name = sf.Name
					}
					nf := field{
						name:       name,
						index:      index,
						goPath:     goPath,
						typ:        sf.Type,
						tagged:     tagged,
						viaPointer: f.viaPointer,
					}
					nf.omitEmpty, nf.omitZero, nf.optionErr = parseOptions(opts)
					fields = append(fields, nf)
					if count[f.typ] > 1 {
						// Two embeddings of the same struct at one depth hide
						// each other's fields: a duplicate makes the name
						// ambiguous.
						fields = append(fields, fields[len(fields)-1])
					}
					continue
				}

				nextCount[ft]++
				if nextCount[ft] == 1 {
					next = append(next, field{name: ft.Name(), index: index, goPath: goPath, typ: ft, viaPointer: viaPointer})
				}
			}
		}
	}

	sort.Slice(fields, func(i, j int) bool {
		x, y := fields[i], fields[j]
		if x.name != y.name {
			return x.name < y.name
		}
		if len(x.index) != len(y.index) {
			return len(x.index) < len(y.index)
		}
		if x.tagged != y.tagged {
			return x.tagged
		}
		return lessIndex(x.index, y.index)
	})

	out := fields[:0]
	for advance, i := 0, 0; i < len(fields); i += advance {
		fi := fields[i]
		for advance = 1; i+advance < len(fields); advance++ {
			if fields[i+advance].name != fi.name {
				break
			}
		}
		if advance == 1 {
			out = append(out, fi)
			continue
		}
		group := fields[i : i+advance]
		if len(group[0].index) == len(group[1].index) && group[0].tagged == group[1].tagged {
			continue
		}
		out = append(out, group[0])
	}
	fields = out

	sort.Slice(fields, func(i, j int) bool { return lessIndex(fields[i].index, fields[j].index) })
	return fields
}

func lessIndex(a, b []int) bool {
	for k, x := range a {
		if k >= len(b) {
			return false
		}
		if x != b[k] {
			return x < b[k]
		}
	}
	return len(a) < len(b)
}

// validTagName reports whether encoding/json accepts name as a key.
func validTagName(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range name {
		switch {
		case strings.ContainsRune("!#$%&()*+-./:;<=>?@[]^_{|}~ ", c):
		case !unicode.IsLetter(c) && !unicode.IsDigit(c):
			return false
		}
	}
	return true
}

// parseOptions reads the options after the name of a json tag. An option
// other than omitempty and omitzero is refused with a reason, since a tag is
// not checked at compile time and a typo would otherwise be silent.
func parseOptions(opts string) (omitEmpty, omitZero bool, reason string) {
	for _, opt := range strings.Split(opts, ",") {
		switch opt {
		case "":
		case "omitempty":
			omitEmpty = true
		case "omitzero":
			omitZero = true
		case "string":
			if reason == "" {
				reason = `the json option "string" is not supported`
			}
		default:
			if reason == "" {
				reason = `unknown json option "` + opt + `"`
			}
		}
	}
	return omitEmpty, omitZero, reason
}
