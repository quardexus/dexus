// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package config

import (
	"bytes"
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// keepHandwriting puts the values of next into the text of existing if a person
// has written into it. A text it cannot follow is replaced as a whole.
func keepHandwriting(existing, next []byte) []byte {
	windows := bytes.Contains(existing, []byte("\r\n"))
	existing = bytes.ReplaceAll(existing, []byte("\r\n"), []byte("\n"))
	var old, wanted yaml.Node
	if yaml.Unmarshal(existing, &old) != nil || yaml.Unmarshal(next, &wanted) != nil ||
		len(old.Content) != 1 || len(wanted.Content) != 1 || !handwritten(&old) && len(unknownKeys(existing)) == 0 {
		return next
	}
	follow(old.Content[0], wanted.Content[0], reflect.TypeFor[Config]())
	var out bytes.Buffer
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if encoder.Encode(&old) != nil || encoder.Close() != nil || !sameConfig(out.Bytes(), next) {
		return next
	}
	if windows {
		return bytes.ReplaceAll(out.Bytes(), []byte("\n"), []byte("\r\n"))
	}
	return out.Bytes()
}

func handwritten(node *yaml.Node) bool {
	return node.HeadComment != "" || node.LineComment != "" || node.FootComment != "" || node.Kind == yaml.AliasNode ||
		slices.ContainsFunc(node.Content, handwritten)
}

// follow changes in old only what differs from wanted. The type tells a
// structure, whose unknown keys stay, from a map, all of whose keys count.
func follow(old, wanted *yaml.Node, t reflect.Type) {
	if same(old, wanted) {
		return
	}
	t = pointed(t)
	switch {
	case old.Kind == yaml.MappingNode && wanted.Kind == yaml.MappingNode && (t.Kind() == reflect.Struct || t.Kind() == reflect.Map):
		types := keyTypes(t)
		for i := 0; i+1 < len(old.Content); {
			name := old.Content[i].Value
			kind := types[name]
			if t.Kind() == reflect.Map {
				kind = t.Elem()
			}
			if value := valueOf(wanted, name); value != nil {
				follow(old.Content[i+1], value, kind)
			} else if kind != nil {
				old.Content = slices.Delete(old.Content, i, i+2)
				continue
			}
			i += 2
		}
		var present map[string]any // also what comes from an anchor
		_ = old.Decode(&present)
		for i := 0; i+1 < len(wanted.Content); i += 2 {
			if valueOf(old, wanted.Content[i].Value) != nil {
				continue
			}
			var value any
			_ = wanted.Content[i+1].Decode(&value)
			before, found := present[wanted.Content[i].Value]
			empty := t.Kind() == reflect.Struct && (value == nil || reflect.ValueOf(value).IsZero()) // means the same as no key
			if found && !reflect.DeepEqual(before, value) || !found && !empty {
				old.Content = append(old.Content, wanted.Content[i], wanted.Content[i+1])
			}
		}
	case old.Kind == yaml.SequenceNode && wanted.Kind == yaml.SequenceNode && t == reflect.TypeFor[[]Module]():
		items := make([]*yaml.Node, len(wanted.Content))
		for k, item := range wanted.Content {
			items[k] = item
			for _, before := range old.Content {
				if same(valueOf(before, "name"), valueOf(item, "name")) {
					follow(before, item, t.Elem())
					items[k] = before
					break
				}
			}
		}
		old.Content = items
	default:
		head, line, foot := old.HeadComment, old.LineComment, old.FootComment
		*old = *wanted
		old.HeadComment, old.LineComment, old.FootComment = head, line, foot
	}
}

func pointed(t reflect.Type) reflect.Type {
	if t == nil {
		return reflect.TypeFor[any]()
	}
	if t.Kind() == reflect.Pointer {
		return t.Elem()
	}
	return t
}

// keyTypes are the keys of a structure in its file.
func keyTypes(t reflect.Type) map[string]reflect.Type {
	types := map[string]reflect.Type{}
	for i := 0; t.Kind() == reflect.Struct && i < t.NumField(); i++ {
		field := t.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if field.IsExported() && name != "-" {
			types[cmp.Or(name, strings.ToLower(field.Name))] = field.Type
		}
	}
	return types
}

func valueOf(mapping *yaml.Node, name string) *yaml.Node {
	for i := 0; mapping != nil && mapping.Kind == yaml.MappingNode && i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == name {
			return mapping.Content[i+1]
		}
	}
	return nil
}

func same(a, b *yaml.Node) bool {
	var left, right any
	return a != nil && b != nil && a.Decode(&left) == nil && b.Decode(&right) == nil && reflect.DeepEqual(left, right)
}

// sameConfig makes sure that the followed text means what was to be saved.
func sameConfig(text, next []byte) bool {
	var got, want Config
	return yaml.Unmarshal(text, &got) == nil && yaml.Unmarshal(next, &want) == nil && reflect.DeepEqual(got.Server, want.Server) &&
		reflect.DeepEqual(got.Modules, want.Modules) && reflect.DeepEqual(got.LaunchProfiles, want.LaunchProfiles)
}

// unknownKeys names misspelled and unsupported keys: they do nothing.
func unknownKeys(text []byte) (found []string) {
	var document yaml.Node
	if yaml.Unmarshal(text, &document) != nil || len(document.Content) != 1 {
		return nil
	}
	var look func(node *yaml.Node, t reflect.Type)
	look = func(node *yaml.Node, t reflect.Type) {
		t = pointed(t)
		types := keyTypes(t)
		for i, value := range node.Content {
			switch {
			case t.Kind() == reflect.Slice && node.Kind == yaml.SequenceNode:
				look(value, t.Elem())
			case node.Kind != yaml.MappingNode || i%2 == 0:
			case t.Kind() == reflect.Map:
				look(value, t.Elem())
			case t.Kind() == reflect.Struct:
				if key := node.Content[i-1]; types[key.Value] != nil {
					look(value, types[key.Value])
				} else if key.Value != "<<" {
					found = append(found, fmt.Sprintf("line %d: the key %q is unknown and has no effect", key.Line, key.Value))
				}
			}
		}
	}
	look(document.Content[0], reflect.TypeFor[Config]())
	return found
}
