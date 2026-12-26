package config

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"gopkg.in/yaml.v3"
)

// validateSchema checks YAML bytes against the JSON Schema.
// It returns a slice of ValidationError for each schema violation found.
// An empty slice means the document passed schema validation.
func (p *Pipeline) validateSchema(yamlBytes []byte) []ValidationError {
	// This decode must run before the node walk. It is what refuses an alias bomb.
	var discard any
	if err := yaml.Unmarshal(yamlBytes, &discard); err != nil {
		return []ValidationError{{
			Path:     "",
			Code:     "yaml_parse_error",
			Message:  shortText(err.Error()),
			Severity: SeverityError,
		}}
	}
	var root yaml.Node
	if err := yaml.Unmarshal(yamlBytes, &root); err != nil {
		return []ValidationError{{
			Path:     "",
			Code:     "yaml_parse_error",
			Message:  shortText(err.Error()),
			Severity: SeverityError,
		}}
	}

	doc, convErrs := yamlNodeToJSON(&root)
	if len(convErrs) > 0 {
		return convErrs
	}

	err := p.schema.Validate(doc)
	if err == nil {
		return nil
	}

	verr, ok := err.(*jsonschema.ValidationError)
	if !ok {
		// Defensive: jsonschema.Validate normally returns *jsonschema.ValidationError.
		// This branch handles unexpected error types from the library.
		return []ValidationError{{
			Path:     "",
			Code:     "schema_error",
			Message:  shortText(err.Error()),
			Severity: SeverityError,
		}}
	}

	return flattenValidationErrors(verr, doc, p.schema)
}

// schemaFinding is one leaf error of a ValidationError tree, ready to report.
type schemaFinding struct {
	location []string
	messages []string
}

// flattenValidationErrors reports the leaf errors of a ValidationError tree in
// a fixed order, up to maxPlanErrors.
func flattenValidationErrors(root *jsonschema.ValidationError, doc any, sch *jsonschema.Schema) []ValidationError {
	var findings []schemaFinding
	var refused []refusedKey
	collectLeafErrors(root, doc, &findings, &refused)
	placed, _ := keyFindings(refused, sch, doc)
	findings = append(findings, placed...)
	// Without this sort, the order changes between runs.
	slices.SortFunc(findings, func(a, b schemaFinding) int {
		return cmp.Or(
			slices.CompareFunc(a.location, b.location, compareTokens),
			slices.Compare(a.messages, b.messages),
		)
	})

	var result []ValidationError
	for i, f := range findings {
		if len(result)+len(f.messages) > maxPlanErrors {
			return append(result, leftOut(len(result), SeverityError, fmt.Sprintf("%d schema violations", len(findings)-i)))
		}
		for _, message := range f.messages {
			result = append(result, ValidationError{
				Path:     buildInstancePath(f.location),
				Code:     "schema_violation",
				Message:  message,
				Severity: SeverityError,
			})
		}
	}
	return result
}

// compareTokens puts a shorter token first, so list positions sort as numbers.
func compareTokens(a, b string) int {
	return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b))
}

// collectLeafErrors recursively walks the error tree. Errors with no
// causes are leaf violations. Errors with causes are groupings that
// wrap the real problems. A refused map key goes to refused, because the
// library gives it no location.
func collectLeafErrors(ve *jsonschema.ValidationError, doc any, out *[]schemaFinding, refused *[]refusedKey) {
	if names, ok := ve.ErrorKind.(*kind.PropertyNames); ok {
		for _, leaf := range leafErrors(ve) {
			*refused = append(*refused, refusedKey{url: ve.SchemaURL, key: names.Property, message: leafMessage(leaf)})
		}
		return
	}
	if len(ve.Causes) == 0 {
		messages, isID := structureIDMessages(ve, doc)
		if !isID {
			messages = []string{leafMessage(ve)}
		}
		*out = append(*out, schemaFinding{location: ve.InstanceLocation, messages: messages})
		return
	}
	for _, cause := range ve.Causes {
		collectLeafErrors(cause, doc, out, refused)
	}
}

// leafErrors returns the errors under ve that have no causes, or ve itself.
func leafErrors(ve *jsonschema.ValidationError) []*jsonschema.ValidationError {
	if len(ve.Causes) == 0 {
		return []*jsonschema.ValidationError{ve}
	}
	var leaves []*jsonschema.ValidationError
	for _, cause := range ve.Causes {
		leaves = append(leaves, leafErrors(cause)...)
	}
	return leaves
}

// structureIDMessages returns the messages for a leaf violation of a plan
// structure's id. It reports false for any other leaf.
func structureIDMessages(ve *jsonschema.ValidationError, doc any) ([]string, bool) {
	if strings.HasSuffix(ve.SchemaURL, "#/$defs/StructureConfig/properties/id") {
		structure, id := structureAt(doc, ve.InstanceLocation)
		if id == nil {
			return []string{missingStructureID(structure)}, true
		}
		return []string{fmt.Sprintf("%s has %s; it takes a lowercase hyphenated UUID that is not all zeros", structure, givenID(id))}, true
	}

	required, ok := ve.ErrorKind.(*kind.Required)
	if !ok || !strings.HasSuffix(ve.SchemaURL, "#/$defs/StructureConfig") || !slices.Contains(required.Missing, "id") {
		return nil, false
	}
	structure, _ := structureAt(doc, ve.InstanceLocation)
	messages := []string{missingStructureID(structure)}
	others := slices.DeleteFunc(slices.Clone(required.Missing), func(name string) bool { return name == "id" })
	if len(others) > 0 {
		rest := *ve
		rest.ErrorKind = &kind.Required{Missing: others}
		messages = append(messages, rest.Error())
	}
	return messages, true
}

// givenID describes a refused structure id for a message.
func givenID(id any) string {
	switch v := id.(type) {
	case string:
		return "`id` " + quoteKey(v)
	case json.Number, bool:
		return fmt.Sprintf("`id` %v", v)
	case []any:
		// Aliases can make a short list very long when it is written out.
		return "a list as its `id`"
	case map[string]any:
		return "a mapping as its `id`"
	case time.Time:
		return "a date as its `id`"
	default:
		return "an `id` that is not text"
	}
}

func missingStructureID(structure string) string {
	return structure + " has no `id`. If an earlier version of this plan has this structure, copy its `id`. If the structure is new, give it a new UUID."
}

// structureAt describes the plan structure a location points into, by name
// when it has one and by position when it does not. It also returns its id.
func structureAt(doc any, location []string) (string, any) {
	if len(location) < 2 {
		return "a structure", nil
	}
	described := fmt.Sprintf("structures[%s]", location[1])
	plan, _ := doc.(map[string]any)
	structures, _ := plan["structures"].([]any)
	i, err := strconv.Atoi(location[1])
	if err != nil || i >= len(structures) {
		return described, nil
	}
	structure, _ := structures[i].(map[string]any)
	if name, _ := structure["name"].(string); name != "" {
		described = "structure " + quoteKey(name)
	}
	return described, structure["id"]
}

// leafMessage returns the message to report for a leaf schema violation.
func leafMessage(ve *jsonschema.ValidationError) string {
	// The library reports only "'not' failed", which names neither field.
	if _, isNot := ve.ErrorKind.(*kind.Not); isNot && strings.HasSuffix(ve.SchemaURL, "#/$defs/StructureQualification") {
		return "max_group_volume_per_leg and max_group_volume_per_leg_fraction must not both be above 0"
	}
	// The library's type message omits the accepted names, and its enum message omits the value sent.
	if strings.HasSuffix(ve.SchemaURL, "#/$defs/StreamConfig/properties/freeze_on_demotion") {
		const accepted = `it takes "freeze_owner" or "no_effect"`
		switch k := ve.ErrorKind.(type) {
		case *kind.Type:
			return fmt.Sprintf("freeze_on_demotion is JSON type %s; %s", k.Got, accepted)
		case *kind.Enum:
			return fmt.Sprintf("freeze_on_demotion is %s; %s", quoteKey(fmt.Sprint(k.Got)), accepted)
		}
	}
	// The library reports only "false schema" for a block a structure type refuses.
	if _, isFalse := ve.ErrorKind.(*kind.FalseSchema); isFalse && strings.Contains(ve.SchemaURL, "#/$defs/StructureConfig/allOf/") && len(ve.InstanceLocation) > 0 {
		return fmt.Sprintf("a structure of this type takes no %q block", ve.InstanceLocation[len(ve.InstanceLocation)-1])
	}
	// A workaround: the library prints the plan's own text in full for these two.
	switch k := ve.ErrorKind.(type) {
	case *kind.Pattern:
		return fmt.Sprintf("%s does not match pattern %s", quoteKey(k.Got), k.Want)
	case *kind.AdditionalProperties:
		return fmt.Sprintf("additional properties %s not allowed", listNames(slices.Sorted(slices.Values(k.Properties))))
	}
	short := *ve
	short.InstanceLocation = make([]string, len(ve.InstanceLocation))
	for i, token := range ve.InstanceLocation {
		short.InstanceLocation[i] = shortKey(token)
	}
	return short.Error()
}

// buildInstancePath joins instance location tokens into a JSON Pointer path.
// Returns empty string for the root document.
func buildInstancePath(tokens []string) string {
	if len(tokens) == 0 {
		return ""
	}
	var b strings.Builder
	for _, token := range tokens {
		b.WriteString("/")
		b.WriteString(pointerToken(token))
	}
	return b.String()
}

// pointerEscaper writes a key as a JSON Pointer token, per RFC 6901.
var pointerEscaper = strings.NewReplacer("~", "~0", "/", "~1")

// pointerToken escapes key for a JSON Pointer path.
func pointerToken(key string) string {
	return pointerEscaper.Replace(key)
}

// maxYAMLNodes bounds how many nodes and merges conversion may visit.
const maxYAMLNodes = 1_000_000

// maxYAMLDepth bounds nesting.
const maxYAMLDepth = 64

type yamlConverter struct {
	errs     []ValidationError
	active   map[*yaml.Node]bool
	reported map[*yaml.Node]bool
	keys     map[*yaml.Node]yamlKey
	scalars  map[*yaml.Node]any
	visited  uint
	depth    uint
	tooDeep  bool
	stopped  bool
}

type yamlKey struct {
	text string
	ok   bool
}

// yamlPath is a JSON Pointer kept as parent links.
type yamlPath struct {
	parent  *yamlPath
	segment string
}

func (p *yamlPath) child(segment string) *yamlPath {
	return &yamlPath{parent: p, segment: segment}
}

func (p *yamlPath) String() string {
	var segments []string
	for at := p; at != nil; at = at.parent {
		segments = append(segments, at.segment)
	}
	var b strings.Builder
	for i := len(segments) - 1; i >= 0; i-- {
		b.WriteString("/")
		b.WriteString(shortPathKey(segments[i]))
	}
	return b.String()
}

// yamlNodeToJSON converts a decoded YAML tree into the value shapes the
// schema validator reads. Numbers become json.Number holding their exact text.
func yamlNodeToJSON(root *yaml.Node) (any, []ValidationError) {
	c := &yamlConverter{
		active:   map[*yaml.Node]bool{},
		reported: map[*yaml.Node]bool{},
		keys:     map[*yaml.Node]yamlKey{},
		scalars:  map[*yaml.Node]any{},
	}
	v := c.node(root, nil)
	return v, c.errs
}

// record appends an error until the cap, then records the cap once.
func (c *yamlConverter) record(path *yamlPath, code, message string) {
	if c.stopped {
		return
	}
	if len(c.errs) == maxPlanErrors {
		c.errs = append(c.errs, ValidationError{
			Path:     path.String(),
			Code:     "too_many_errors",
			Message:  fmt.Sprintf("conversion stopped after %d errors", maxPlanErrors),
			Severity: SeverityError,
		})
		c.stopped = true
		return
	}
	c.errs = append(c.errs, ValidationError{Path: path.String(), Code: code, Message: message, Severity: SeverityError})
}

// fail records one error per source node, so alias expansion does not repeat it.
func (c *yamlConverter) fail(n *yaml.Node, path *yamlPath, code, message string) {
	if c.reported[n] {
		return
	}
	c.reported[n] = true
	c.record(path, code, message)
}

// spend counts one step against the budget and reports whether conversion may go on.
func (c *yamlConverter) spend(path *yamlPath) bool {
	if c.stopped {
		return false
	}
	c.visited++
	if c.visited > maxYAMLNodes {
		c.record(path, "document_too_large", fmt.Sprintf("the document expands to more than %d nodes", maxYAMLNodes))
		c.stopped = true
		return false
	}
	return true
}

// descend enters one level of nesting and reports whether the limit allows it.
func (c *yamlConverter) descend(path *yamlPath) bool {
	c.depth++
	if c.depth <= maxYAMLDepth {
		return true
	}
	if !c.tooDeep {
		c.tooDeep = true
		c.record(path, "document_too_deep", fmt.Sprintf("the walk reached depth %d, counting each alias and merge followed; the limit is %d", c.depth, maxYAMLDepth))
	}
	return false
}

func (c *yamlConverter) ascend() {
	c.depth--
}

// alias follows an alias node, refusing one that refers to itself.
func (c *yamlConverter) alias(n *yaml.Node, path *yamlPath, follow func(*yaml.Node) any) any {
	if c.active[n.Alias] {
		c.fail(n, path, "alias_cycle", "an alias refers to a node that contains it")
		return nil
	}
	c.active[n.Alias] = true
	defer delete(c.active, n.Alias)
	return follow(n.Alias)
}

func (c *yamlConverter) node(n *yaml.Node, path *yamlPath) any {
	if !c.spend(path) {
		return nil
	}
	defer c.ascend()
	if !c.descend(path) {
		return nil
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil
		}
		return c.node(n.Content[0], path)
	case yaml.AliasNode:
		return c.alias(n, path, func(target *yaml.Node) any { return c.node(target, path) })
	case yaml.SequenceNode:
		out := make([]any, len(n.Content))
		for i, item := range n.Content {
			if c.stopped {
				break
			}
			out[i] = c.node(item, path.child(strconv.Itoa(i)))
		}
		return out
	case yaml.MappingNode:
		return c.mapping(n, path)
	case yaml.ScalarNode:
		return c.scalar(n, path)
	default:
		return nil
	}
}

func isMergeKey(k *yaml.Node) bool {
	return k.Kind == yaml.ScalarNode && k.Value == "<<" && (k.Tag == "" || k.Tag == "!" || k.ShortTag() == "!!merge")
}

func (c *yamlConverter) mapping(n *yaml.Node, path *yamlPath) map[string]any {
	out := make(map[string]any, len(n.Content)/2)
	c.fill(n, path, out)
	return out
}

// fill applies the merge rule: it adds each key of n that out does not already
// hold, then the keys of n's merges, the first merged mapping winning.
func (c *yamlConverter) fill(n *yaml.Node, path *yamlPath, out map[string]any) {
	seen := make(map[string]bool, len(n.Content)/2)
	var merge *yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if !c.spend(path) {
			return
		}
		if isMergeKey(k) {
			if merge != nil {
				c.fail(k, path.child("<<"), "duplicate_key", "mapping key \"<<\" appears more than once")
				continue
			}
			merge = v
			continue
		}
		key, ok := c.key(k, path)
		if !ok {
			continue
		}
		at := path.child(key)
		if seen[key] {
			c.fail(k, at, "duplicate_key", fmt.Sprintf("mapping key %s appears more than once after conversion to JSON", quoteKey(key)))
			continue
		}
		seen[key] = true
		value := c.node(v, at)
		if _, exists := out[key]; !exists {
			out[key] = value
		}
	}
	if merge != nil {
		c.merge(merge, path, out)
	}
}

// maxPathKey bounds how much of a key a path or message repeats.
const maxPathKey = 64

// cutText cuts text to its first limit bytes, on a rune boundary.
func cutText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

// maxErrorText bounds how much of a library's error text a message repeats.
const maxErrorText = 1000

// shortText is a library's error text for a message, stating the full length when it was cut.
func shortText(text string) string {
	if len(text) <= maxErrorText {
		return text
	}
	return fmt.Sprintf("%s... (%d bytes)", cutText(text, maxErrorText), len(text))
}

// shortKey cuts key, marked with "..." when it was cut. It does not escape.
// The library escapes message tokens, and shortPathKey escapes path tokens.
func shortKey(key string) string {
	if len(key) <= maxPathKey {
		return key
	}
	return cutText(key, maxPathKey) + "..."
}

// shortPathKey is an escaped path token for key. It cuts before it escapes,
// so the cut never splits an escape pair.
func shortPathKey(key string) string {
	return pointerToken(shortKey(key))
}

// quoteKey quotes a key for a message, stating the full length outside the
// quotes when the key was cut.
func quoteKey(key string) string {
	if len(key) <= maxPathKey {
		return strconv.Quote(key)
	}
	return fmt.Sprintf("%q... (%d bytes)", cutText(key, maxPathKey), len(key))
}

func (c *yamlConverter) merge(m *yaml.Node, path *yamlPath, out map[string]any) {
	if m.Kind != yaml.SequenceNode {
		c.mergeOne(m, path, out)
		return
	}
	for _, item := range m.Content {
		c.mergeOne(item, path, out)
	}
}

// mergeOne accepts a mapping or an alias to a mapping and refuses any other node.
func (c *yamlConverter) mergeOne(m *yaml.Node, path *yamlPath, out map[string]any) {
	if !c.spend(path) {
		return
	}
	defer c.ascend()
	if !c.descend(path) {
		return
	}
	target := m
	if m.Kind == yaml.AliasNode {
		target = m.Alias
	}
	if target == nil || target.Kind != yaml.MappingNode {
		c.fail(m, path, "invalid_merge", "a << merge must name a mapping or a list of mappings")
		return
	}
	apply := func(target *yaml.Node) any {
		c.fill(target, path, out)
		return nil
	}
	if m.Kind == yaml.AliasNode {
		c.alias(m, path, apply)
		return
	}
	apply(m)
}

// key converts a mapping key once per source node, however many aliases reach it.
func (c *yamlConverter) key(k *yaml.Node, path *yamlPath) (string, bool) {
	if k.Kind == yaml.AliasNode {
		k = k.Alias
	}
	if cached, done := c.keys[k]; done {
		return cached.text, cached.ok
	}
	text, ok := c.convertKey(k, path)
	c.keys[k] = yamlKey{text: text, ok: ok}
	return text, ok
}

// maxKeyLength bounds a mapping key, so hashing one stays cheap however often an alias reaches it.
const maxKeyLength = 1024

func (c *yamlConverter) convertKey(k *yaml.Node, path *yamlPath) (string, bool) {
	if k.Kind != yaml.ScalarNode {
		c.fail(k, path, "invalid_key", "a mapping key must be a scalar")
		return "", false
	}
	if len(k.Value) > maxKeyLength {
		c.fail(k, path, "invalid_key", fmt.Sprintf("a mapping key is %d bytes long; the limit is %d", len(k.Value), maxKeyLength))
		return "", false
	}
	var v any
	if err := k.Decode(&v); err != nil {
		c.fail(k, path, "invalid_key", shortText(err.Error()))
		return "", false
	}
	return stringifyKey(v), true
}

// scalar converts a scalar once per source node, however many aliases reach it.
func (c *yamlConverter) scalar(n *yaml.Node, path *yamlPath) any {
	if v, done := c.scalars[n]; done {
		return v
	}
	v := c.convertScalar(n, path)
	c.scalars[n] = v
	return v
}

// isNumber reports whether a scalar is an authored number. A plain string
// scalar counts when it has number form.
func isNumber(n *yaml.Node) bool {
	switch n.ShortTag() {
	case "!!int", "!!float":
		return true
	case "!!str":
		return n.Style == 0 && dec.LooksLikeNumber(n.Value)
	default:
		return false
	}
}

func (c *yamlConverter) convertScalar(n *yaml.Node, path *yamlPath) any {
	if isNumber(n) {
		if _, err := dec.Parse(n.Value); err != nil {
			c.fail(n, path, "invalid_number", err.Error())
			return nil
		}
		return json.Number(n.Value)
	}
	var v any
	if err := n.Decode(&v); err != nil {
		c.fail(n, path, "yaml_parse_error", shortText(err.Error()))
		return nil
	}
	return v
}

// stringifyKey converts a non-string map key to its string representation.
// Used for YAML maps with numeric keys (e.g., rate table levels).
func stringifyKey(k any) string {
	switch v := k.(type) {
	case string:
		return v
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return fmt.Sprintf("%v", v)
	}
}
