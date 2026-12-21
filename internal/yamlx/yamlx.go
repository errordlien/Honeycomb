// Package yamlx holds the generic YAML tree helpers Honeycomb uses to layer
// a user's Advanced-view overrides on top of the config it generates.
//
// Trees are the shapes yaml.v3 decodes into: map[string]any, []any and
// scalars. Maps merge key by key; lists and scalars are replaced whole.
package yamlx

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Overrides is what Honeycomb stores for a service: the keys the user set
// by hand, and the generated keys they removed.
type Overrides struct {
	Set   map[string]any `yaml:"set,omitempty" json:"set,omitempty"`
	Unset []string       `yaml:"unset,omitempty" json:"unset,omitempty"`
}

// Empty reports whether the overrides change nothing.
func (o Overrides) Empty() bool { return len(o.Set) == 0 && len(o.Unset) == 0 }

// Apply returns base with the overrides layered on top. base is not modified.
func (o Overrides) Apply(base map[string]any) map[string]any {
	out := Clone(base).(map[string]any)
	for _, p := range o.Unset {
		deletePath(out, splitPath(p))
	}
	mergeInto(out, o.Set)
	return out
}

// Diff works out the overrides that turn base into edited. Keys present in
// edited with a different value (or absent from base) go into Set; keys in
// base but missing from edited go into Unset.
func Diff(base, edited map[string]any) Overrides {
	o := Overrides{Set: map[string]any{}}
	diffInto(o.Set, &o.Unset, nil, base, edited)
	sort.Strings(o.Unset)
	if len(o.Set) == 0 {
		o.Set = nil
	}
	return o
}

func diffInto(set map[string]any, unset *[]string, prefix []string, base, edited map[string]any) {
	for k, ev := range edited {
		bv, ok := base[k]
		if !ok {
			set[k] = Clone(ev)
			continue
		}
		bm, bIsMap := bv.(map[string]any)
		em, eIsMap := ev.(map[string]any)
		if bIsMap && eIsMap {
			child := map[string]any{}
			diffInto(child, unset, append(append([]string{}, prefix...), k), bm, em)
			if len(child) > 0 {
				set[k] = child
			}
			continue
		}
		if !Equal(bv, ev) {
			set[k] = Clone(ev)
		}
	}
	for k := range base {
		if _, ok := edited[k]; !ok {
			*unset = append(*unset, joinPath(append(append([]string{}, prefix...), k)))
		}
	}
}

// Paths lists every leaf path the overrides touch, for showing the user
// which keys they have customised.
func (o Overrides) Paths() []string {
	var out []string
	var walk func(prefix []string, m map[string]any)
	walk = func(prefix []string, m map[string]any) {
		for k, v := range m {
			p := append(append([]string{}, prefix...), k)
			if child, ok := v.(map[string]any); ok && len(child) > 0 {
				walk(p, child)
				continue
			}
			out = append(out, joinPath(p))
		}
	}
	walk(nil, o.Set)
	for _, u := range o.Unset {
		out = append(out, u+" (removed)")
	}
	sort.Strings(out)
	return out
}

func mergeInto(dst, src map[string]any) {
	for k, sv := range src {
		if sm, ok := sv.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				mergeInto(dm, sm)
				continue
			}
		}
		dst[k] = Clone(sv)
	}
}

func deletePath(m map[string]any, path []string) {
	if len(path) == 0 {
		return
	}
	if len(path) == 1 {
		delete(m, path[0])
		return
	}
	if child, ok := m[path[0]].(map[string]any); ok {
		deletePath(child, path[1:])
	}
}

// Paths use "." between keys; a literal "." inside a key is escaped as "\.".
func joinPath(p []string) string {
	esc := make([]string, len(p))
	for i, s := range p {
		esc[i] = strings.ReplaceAll(s, ".", `\.`)
	}
	return strings.Join(esc, ".")
}

func splitPath(s string) []string {
	var out []string
	var cur strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s) && s[i+1] == '.':
			cur.WriteByte('.')
			i++
		case s[i] == '.':
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(s[i])
		}
	}
	return append(out, cur.String())
}

// Clone deep-copies a YAML tree.
func Clone(v any) any {
	switch t := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, x := range t {
			m[k] = Clone(x)
		}
		return m
	case []any:
		l := make([]any, len(t))
		for i, x := range t {
			l[i] = Clone(x)
		}
		return l
	default:
		return v
	}
}

// Equal compares two YAML trees, treating all integer kinds as the same.
func Equal(a, b any) bool {
	return reflect.DeepEqual(Normalize(a), Normalize(b))
}

// Normalize converts a tree built from Go values (structs aside) into the
// shapes yaml.v3 produces when decoding, so generated and parsed trees
// compare cleanly.
func Normalize(v any) any {
	switch t := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, x := range t {
			m[k] = Normalize(x)
		}
		return m
	case []any:
		l := make([]any, len(t))
		for i, x := range t {
			l[i] = Normalize(x)
		}
		return l
	case []string:
		l := make([]any, len(t))
		for i, x := range t {
			l[i] = x
		}
		return l
	case []map[string]any:
		l := make([]any, len(t))
		for i, x := range t {
			l[i] = Normalize(x)
		}
		return l
	case int64:
		return int(t)
	case int32:
		return int(t)
	case uint:
		return int(t)
	case uint64:
		return int(t)
	case float32:
		return float64(t)
	default:
		return v
	}
}

// Parse decodes a YAML document that must be a mapping at the top.
func Parse(data []byte) (map[string]any, error) {
	var v any
	if err := yaml.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	if v == nil {
		return map[string]any{}, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the top level must be a mapping of keys, not a %T", v)
	}
	return m, nil
}

// Marshal encodes a tree with sorted keys and two-space indentation.
func Marshal(v any) ([]byte, error) {
	var b strings.Builder
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(Normalize(v)); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return []byte(b.String()), nil
}

// Get returns the value at a dotted path, and whether it exists.
func Get(m map[string]any, path string) (any, bool) {
	var cur any = m
	for _, k := range splitPath(path) {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = mm[k]; !ok {
			return nil, false
		}
	}
	return cur, true
}
