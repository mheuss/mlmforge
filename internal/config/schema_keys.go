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
	cost   walkCost
}

// walkCost counts the work one walk did.
type walkCost struct {
	visits      uint64
	lookups     uint64
	validations uint64
	placements  uint64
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
// The walk goes only where the validator would report an error. It takes the
// branch an if picks, and enters an anyOf or oneOf only when every branch
// fails. It does not follow unevaluatedProperties, unevaluatedItems,
// $dynamicRef, contains or schema-form dependencies. It follows $recursiveRef
// to its static target, where the validator resolves it at run time. The plan
// schema uses none of these.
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
	l.cost.visits++
	if stopsBeforeChildren(s, v) {
		return
	}

	l.walk(s.Ref, v, at)
	if s.Ref != nil && s.DraftVersion < 2019 {
		return
	}
	l.walk(s.RecursiveRef, v, at)
	for _, b := range s.AllOf {
		l.walk(b, v, at)
	}
	for _, branches := range [][]*jsonschema.Schema{s.AnyOf, s.OneOf} {
		if l.noneMatch(branches, v) {
			for _, b := range branches {
				l.walk(b, v, at)
			}
		}
	}
	if s.If != nil {
		if l.matches(s.If, v) {
			l.walk(s.Then, v, at)
		} else {
			l.walk(s.Else, v, at)
		}
	}

	switch x := v.(type) {
	case map[string]any:
		l.object(s, x, at, path)
	case []any:
		l.array(s, x, at)
	}
}

// stopsBeforeChildren reports whether the validator returns on v before it
// checks anything inside it. A container under const or enum counts as a
// stop, which can only leave a key unplaced.
func stopsBeforeChildren(s *jsonschema.Schema, v any) bool {
	if s.Bool != nil {
		return true
	}
	var t string
	switch v.(type) {
	case map[string]any:
		t = "object"
	case []any:
		t = "array"
	default:
		return false
	}
	if s.Types != nil && !s.Types.IsEmpty() && !slices.Contains(s.Types.ToStrings(), t) {
		return true
	}
	return s.Const != nil || s.Enum != nil
}

func (l *keyLocator) matches(s *jsonschema.Schema, v any) bool {
	l.cost.validations++
	return s.Validate(v) == nil
}

// noneMatch reports whether v fails every branch. Only then does the validator
// report errors from inside the branches.
func (l *keyLocator) noneMatch(branches []*jsonschema.Schema, v any) bool {
	for _, b := range branches {
		if l.matches(b, v) {
			return false
		}
	}
	return true
}

func (l *keyLocator) object(s *jsonschema.Schema, obj map[string]any, at []string, path string) {
	if s.PropertyNames != nil {
		l.placeKeys(s.PropertyNames.Location, obj, at, path)
	}
	for name, dep := range s.DependentSchemas {
		if _, held := obj[name]; held {
			l.walk(dep, obj, at)
		}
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

// placeKeys records each wanted key for url that obj holds. It looks keys up
// from the smaller set, so many tables with a bad key each stay linear.
func (l *keyLocator) placeKeys(url string, obj map[string]any, at []string, path string) {
	wanted := l.wanted[url]
	place := func(key string) {
		l.found[refusedSite{url: url, key: key, path: path}] = slices.Clone(at)
	}
	if len(wanted) <= len(obj) {
		for key := range wanted {
			l.cost.lookups++
			if _, held := obj[key]; held {
				place(key)
			}
		}
		return
	}
	for key := range obj {
		l.cost.lookups++
		if wanted[key] {
			place(key)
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
// Two rules that refuse the same key in the same object with the same message
// give one finding. Two different keys stay two findings, even when their
// messages cut to the same text.
func keyFindings(refused []refusedKey, sch *jsonschema.Schema, doc any) ([]schemaFinding, walkCost) {
	if len(refused) == 0 {
		return nil, walkCost{}
	}
	l := newKeyLocator(refused).locate(sch, doc)
	found := l.found
	byKey := map[refusedKey][][]string{}
	for site, at := range found {
		k := refusedKey{url: site.url, key: site.key}
		byKey[k] = append(byKey[k], at)
	}

	var findings []schemaFinding
	type placedError struct{ path, key, message string }
	done := map[placedError]bool{}
	add := func(at []string, key, message string) {
		l.cost.placements++
		once := placedError{path: buildInstancePath(at), key: key, message: message}
		if done[once] {
			return
		}
		done[once] = true
		findings = append(findings, schemaFinding{location: at, messages: []string{message}})
	}
	// Each table that holds a key refuses it once, so a key in many tables
	// repeats in refused. Place each refusal once.
	placed := map[refusedKey]bool{}
	for _, r := range refused {
		if placed[r] {
			continue
		}
		placed[r] = true
		paths := byKey[refusedKey{url: r.url, key: r.key}]
		if len(paths) == 0 {
			add(nil, r.key, r.message)
			continue
		}
		for _, at := range paths {
			add(at, r.key, r.message)
		}
	}
	return findings, l.cost
}
