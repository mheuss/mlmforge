package config

import (
	"slices"
	"strconv"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// refusedKey is a map key that a propertyNames schema refused.
//
// The schema library checks each key as an instance of its own, so the error
// it returns has no location. The holding object's error is dropped when the
// object has only that one error, so its parent's location cannot be trusted
// either.
type refusedKey struct {
	url     string
	key     string
	message string
}

// keyLocator finds the objects that hold refused keys, by walking the plan and
// the schema together once for all of them.
type keyLocator struct {
	wanted map[string]map[string]bool
	found  map[refusedSite][]string
	seen   map[schemaVisit]bool
	visits uint64
}

// refusedSite is one object that holds a refused key.
type refusedSite struct {
	url  string
	key  string
	path string
}

// schemaVisit is one schema applied at one place in the plan.
type schemaVisit struct {
	schema *jsonschema.Schema
	path   string
}

func newKeyLocator(refused []refusedKey) *keyLocator {
	l := &keyLocator{
		wanted: map[string]map[string]bool{},
		found:  map[refusedSite][]string{},
		seen:   map[schemaVisit]bool{},
	}
	for _, r := range refused {
		if l.wanted[r.url] == nil {
			l.wanted[r.url] = map[string]bool{}
		}
		l.wanted[r.url][r.key] = true
	}
	return l
}

// locate walks doc under sch and records where each refused key is held.
//
// It follows every branch of allOf, anyOf and oneOf, and both then and else,
// whether or not that branch applied. A key can be placed in an object that
// only a branch that did not apply would constrain. In the plan schema that
// needs the same key, refused by the same propertyNames schema, in a second
// object. The walk does not follow unevaluatedProperties, unevaluatedItems,
// $dynamicRef or contains, which the plan schema does not use.
func (l *keyLocator) locate(sch *jsonschema.Schema, doc any) *keyLocator {
	l.walk(sch, doc, nil)
	return l
}

func (l *keyLocator) walk(s *jsonschema.Schema, v any, at []string) {
	if s == nil {
		return
	}
	path := buildInstancePath(at)
	visit := schemaVisit{schema: s, path: path}
	if l.seen[visit] {
		return
	}
	l.seen[visit] = true
	l.visits++

	l.walk(s.Ref, v, at)
	l.walk(s.RecursiveRef, v, at)
	for _, branches := range [][]*jsonschema.Schema{s.AllOf, s.AnyOf, s.OneOf} {
		for _, b := range branches {
			l.walk(b, v, at)
		}
	}
	l.walk(s.Then, v, at)
	l.walk(s.Else, v, at)

	switch x := v.(type) {
	case map[string]any:
		l.object(s, x, at, path)
	case []any:
		l.array(s, x, at)
	}
}

func (l *keyLocator) object(s *jsonschema.Schema, obj map[string]any, at []string, path string) {
	if s.PropertyNames != nil {
		url := s.PropertyNames.Location
		for key := range l.wanted[url] {
			if _, held := obj[key]; held {
				l.found[refusedSite{url: url, key: key, path: path}] = slices.Clone(at)
			}
		}
	}
	for _, dep := range s.DependentSchemas {
		l.walk(dep, obj, at)
	}
	for key, child := range obj {
		next := append(slices.Clip(at), key)
		matched := false
		if ps, ok := s.Properties[key]; ok {
			l.walk(ps, child, next)
			matched = true
		}
		for re, ps := range s.PatternProperties {
			if re.MatchString(key) {
				l.walk(ps, child, next)
				matched = true
			}
		}
		if extra, ok := s.AdditionalProperties.(*jsonschema.Schema); ok && !matched {
			l.walk(extra, child, next)
		}
	}
}

func (l *keyLocator) array(s *jsonschema.Schema, items []any, at []string) {
	for i, item := range items {
		next := append(slices.Clip(at), strconv.Itoa(i))
		switch {
		case i < len(s.PrefixItems):
			l.walk(s.PrefixItems[i], item, next)
		case s.Items2020 != nil:
			l.walk(s.Items2020, item, next)
		}
		switch items := s.Items.(type) {
		case *jsonschema.Schema:
			l.walk(items, item, next)
		case []*jsonschema.Schema:
			if i < len(items) {
				l.walk(items[i], item, next)
			} else if extra, ok := s.AdditionalItems.(*jsonschema.Schema); ok {
				l.walk(extra, item, next)
			}
		}
	}
}

// keyFindings turns refused keys into findings, one for each object that holds
// the key. A key no walk placed keeps an empty location, as the library gave it.
func keyFindings(refused []refusedKey, sch *jsonschema.Schema, doc any) []schemaFinding {
	if len(refused) == 0 {
		return nil
	}
	found := newKeyLocator(refused).locate(sch, doc).found
	byKey := map[refusedKey][][]string{}
	for site, at := range found {
		k := refusedKey{url: site.url, key: site.key}
		byKey[k] = append(byKey[k], at)
	}

	var findings []schemaFinding
	done := map[refusedKey]bool{}
	for _, r := range refused {
		if done[r] {
			continue
		}
		done[r] = true
		paths := byKey[refusedKey{url: r.url, key: r.key}]
		if len(paths) == 0 {
			findings = append(findings, schemaFinding{messages: []string{r.message}})
			continue
		}
		for _, at := range paths {
			findings = append(findings, schemaFinding{location: at, messages: []string{r.message}})
		}
	}
	return findings
}
