package networkengine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/shopspring/decimal"
)

// goldenCarryForward reads the stored-envelope fixture, trimmed so an editor's
// trailing newline does not fail the byte comparison.
func goldenCarryForward(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "carry_forward", "envelope.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return strings.TrimSpace(string(b))
}

// carryForwardFixtureInput is the builder input the golden envelope encodes. It
// is in plan structure ID order.
func carryForwardFixtureInput() []CarriedVolume {
	return []CarriedVolume{
		{PlanStructureID: firstPlanID, Name: "primary", SavedStructureID: uuid.MustParse(savedTree), Legs: map[string]LegVolumesDTO{
			"11111111-1111-1111-1111-111111111111": {Left: dec.MustParse("120"), Right: dec.MustParse("80.5")},
			"22222222-2222-2222-2222-222222222222": {Left: dec.MustParse("0"), Right: dec.MustParse("15.25")},
		}},
		{PlanStructureID: secondPlanID, Name: "idle", SavedStructureID: uuid.MustParse(savedTree)},
	}
}

// carriedAs is an entry for firstPlanID that holds legs.
func carriedAs(legs map[string]LegVolumesDTO) CarriedVolume {
	return CarriedVolume{PlanStructureID: firstPlanID, Name: "primary", SavedStructureID: uuid.MustParse(savedTree), Legs: legs}
}

func TestCarryForwardFromMatchesTheGoldenEnvelope(t *testing.T) {
	got, err := CarryForwardFrom(carryForwardFixtureInput())
	if err != nil {
		t.Fatalf("CarryForwardFrom: %v", err)
	}
	if want := goldenCarryForward(t); string(got) != want {
		t.Fatalf("envelope =\n%s\nwant\n%s", got, want)
	}
}

func TestCarryForwardFromWithNoStructuresReturnsNil(t *testing.T) {
	for _, in := range [][]CarriedVolume{nil, {}} {
		got, err := CarryForwardFrom(in)
		if err != nil {
			t.Fatalf("CarryForwardFrom(%v): %v", in, err)
		}
		if got != nil {
			t.Fatalf("CarryForwardFrom(%v) = %s, want nil", in, got)
		}
	}
}

func TestCarryForwardFromStoresANilCarryAsAnEmptyObject(t *testing.T) {
	got, err := CarryForwardFrom([]CarriedVolume{carriedAs(nil)})
	if err != nil {
		t.Fatalf("CarryForwardFrom: %v", err)
	}
	const want = `{"v":2,"structures":{"` + string(firstPlanID) + `":{"name":"primary","saved_structure_id":"` +
		savedTree + `","kind":"binary_legs","carry":{}}}}`
	if string(got) != want {
		t.Fatalf("envelope = %s, want %s", got, want)
	}
}

// Reads the fixture file rather than the structs, so a regenerated golden
// cannot hide a changed version or kind.
func TestCarryForwardFixtureCarriesVersionAndKind(t *testing.T) {
	var parsed struct {
		V          int `json:"v"`
		Structures map[string]struct {
			Kind string `json:"kind"`
		} `json:"structures"`
	}
	if err := json.Unmarshal([]byte(goldenCarryForward(t)), &parsed); err != nil {
		t.Fatalf("fixture is not readable JSON: %v", err)
	}
	// Literals, not the constants: a constant changed alongside a regenerated
	// golden would otherwise move both sides together.
	if parsed.V != 2 {
		t.Fatalf("v = %d, want 2", parsed.V)
	}
	if len(parsed.Structures) == 0 {
		t.Fatal("fixture holds no structures")
	}
	for id, entry := range parsed.Structures {
		if entry.Kind != "binary_legs" {
			t.Errorf("structure %q kind = %q, want %q", id, entry.Kind, "binary_legs")
		}
	}
}

func TestLegVolumesCarryMirrorsTheWireType(t *testing.T) {
	got := jsonTags(t, legVolumesCarry{})
	want := jsonTags(t, LegVolumesDTO{})
	if !slices.Equal(got, want) {
		t.Fatalf("legVolumesCarry json tags %v, want %v", got, want)
	}
}

// assertRefusalNames fails unless err is non-nil, starts with one carry_forward
// prefix and contains want.
func assertRefusalNames(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Errorf("got no error, want one containing %q", want)
		return
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want it to contain %q", err, want)
	}
	if rest, ok := strings.CutPrefix(err.Error(), "carry_forward: "); !ok || strings.Contains(rest, "carry_forward: ") {
		t.Errorf("err = %v, want one carry_forward prefix, at the start", err)
	}
}

func TestCarryForwardFromRefusesABadStructureName(t *testing.T) {
	const entry = `structure "` + string(firstPlanID) + `" name `
	for _, tc := range []struct{ name, want string }{
		{"", entry + "must be non-empty"},
		{"bad\xff", entry + `"bad\xff" is not valid UTF-8`},
		{"nul\x00byte", entry + `"nul\x00byte" holds a NUL byte`},
		{"bad\uFFFD", entry + "\"bad\uFFFD\" contains U+FFFD"},
	} {
		in := carriedAs(nil)
		in.Name = tc.name
		_, err := CarryForwardFrom([]CarriedVolume{in})
		assertRefusalNames(t, err, tc.want)
	}
}

func TestCarryForwardFromRefusesABadID(t *testing.T) {
	for _, tc := range []struct {
		change func(*CarriedVolume)
		want   string
	}{
		{func(c *CarriedVolume) { c.PlanStructureID = "primary" }, `entry "primary": plan structure ID "primary" is not a lowercase hyphenated UUID`},
		{func(c *CarriedVolume) { c.PlanStructureID = config.PlanStructureID(uuid.Nil.String()) }, `entry "primary": the plan structure ID is all zeros`},
		{func(c *CarriedVolume) { c.SavedStructureID = uuid.Nil }, `structure "` + string(firstPlanID) + `" saved_structure_id is the nil UUID`},
	} {
		in := carriedAs(nil)
		tc.change(&in)
		_, err := CarryForwardFrom([]CarriedVolume{in})
		assertRefusalNames(t, err, tc.want)
	}
}

func TestCarryForwardFromRefusesTwoEntriesWithOneID(t *testing.T) {
	first, second := carriedAs(nil), carriedAs(nil)
	second.Name = "renamed"
	_, err := CarryForwardFrom([]CarriedVolume{first, second})
	assertRefusalNames(t, err, `entries "primary" and "renamed" have the same plan structure ID, "`+string(firstPlanID)+`"`)
}

func TestCarryForwardFromRefusesANonCanonicalKey(t *testing.T) {
	for _, tc := range []struct{ key, want string }{
		{"AAAAAAAA-1111-1111-1111-111111111111", `key "AAAAAAAA-1111-1111-1111-111111111111" is not canonical`},
		{"{11111111-1111-1111-1111-111111111111}", `key "{11111111-1111-1111-1111-111111111111}" is not canonical`},
		{"urn:uuid:11111111-1111-1111-1111-111111111111", `key "urn:uuid:11111111-1111-1111-1111-111111111111" is not canonical`},
		{"11111111111111111111111111111111", `key "11111111111111111111111111111111" is not canonical`},
		{"not-a-uuid", `key "not-a-uuid" is not a UUID`},
	} {
		_, err := CarryForwardFrom([]CarriedVolume{carriedAs(map[string]LegVolumesDTO{tc.key: {}})})
		assertRefusalNames(t, err, tc.want)
	}
}

func TestCarryForwardFromRefusesTheNilUUID(t *testing.T) {
	_, err := CarryForwardFrom([]CarriedVolume{carriedAs(map[string]LegVolumesDTO{uuid.Nil.String(): {}})})
	assertRefusalNames(t, err, `key "00000000-0000-0000-0000-000000000000" is the nil UUID`)
}

func TestCarryForwardFromRefusesAnAmountTheReaderCannotParse(t *testing.T) {
	const key = "11111111-1111-1111-1111-111111111111"
	tooLong := dec.Amount{Decimal: decimal.New(1, 64)}
	for name, leg := range map[string]LegVolumesDTO{
		"left":  {Left: tooLong, Right: dec.MustParse("1")},
		"right": {Left: dec.MustParse("1"), Right: tooLong},
	} {
		_, err := CarryForwardFrom([]CarriedVolume{carriedAs(map[string]LegVolumesDTO{key: leg})})
		assertRefusalNames(t, err, `structure "`+string(firstPlanID)+`" key "`+key+`" `+name+`:`)
	}
}

func TestCarryForwardFromReportsTheFirstBadKeyInSortedOrder(t *testing.T) {
	in := []CarriedVolume{carriedAs(map[string]LegVolumesDTO{"yyy": {}, "bbb": {}, "mmm": {}})}
	for range 20 {
		_, err := CarryForwardFrom(in)
		assertRefusalNames(t, err, `key "bbb"`)
	}
}

// assertSameCarryForward compares carried entries in order, treating nil and
// empty legs as equal and amounts as exact decimals.
func assertSameCarryForward(t *testing.T, got, want []CarriedVolume) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d structures, want %d: %v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.PlanStructureID != w.PlanStructureID || g.Name != w.Name || g.SavedStructureID != w.SavedStructureID {
			t.Fatalf("entry %d is %s %q on %s, want %s %q on %s", i,
				g.PlanStructureID, g.Name, g.SavedStructureID, w.PlanStructureID, w.Name, w.SavedStructureID)
		}
		assertSameLegs(t, g.Legs, w.Legs)
	}
}

// assertSameLegs compares leg volumes as exact decimals.
func assertSameLegs(t *testing.T, got, want map[string]LegVolumesDTO) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got legs for %d positions, want %d: %v", len(got), len(want), got)
	}
	for key, w := range want {
		g, ok := got[key]
		if !ok {
			t.Fatalf("no legs for position %s", key)
		}
		if !g.Left.Equal(w.Left.Decimal) || !g.Right.Equal(w.Right.Decimal) {
			t.Fatalf("position %s = left %s right %s, want left %s right %s", key, g.Left, g.Right, w.Left, w.Right)
		}
	}
}

func TestParseCarryForwardReadsTheGoldenEnvelope(t *testing.T) {
	got, err := ParseCarryForward(json.RawMessage(goldenCarryForward(t)))
	if err != nil {
		t.Fatalf("ParseCarryForward: %v", err)
	}
	assertSameCarryForward(t, got, carryForwardFixtureInput())
	if got[1].Legs == nil {
		t.Fatal("the idle entry's legs parsed to a nil map, want a non-nil empty map")
	}
}

func TestParseCarryForwardWithNoInputReturnsNil(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, {}} {
		got, err := ParseCarryForward(raw)
		if err != nil {
			t.Fatalf("ParseCarryForward(%q): %v", raw, err)
		}
		if got != nil {
			t.Fatalf("ParseCarryForward(%q) = %v, want nil", raw, got)
		}
	}
}

func TestParseCarryForwardWithNoStructuresReturnsAnEmptyList(t *testing.T) {
	got, err := ParseCarryForward(json.RawMessage(`{"v":2,"structures":{}}`))
	if err != nil {
		t.Fatalf("ParseCarryForward: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("ParseCarryForward = %#v, want an empty list that is not nil", got)
	}
}

func TestParseCarryForwardRefusesMalformedEnvelopes(t *testing.T) {
	const key = "11111111-1111-1111-1111-111111111111"
	const leg = `{"left":1,"right":2}`
	const id = string(firstPlanID)
	const names = `"name":"primary","saved_structure_id":"` + savedTree + `",`
	entry := func(body string) string {
		return `{"v":2,"structures":{"` + id + `":` + body + `}}`
	}
	withCarry := func(carry string) string {
		return entry(`{` + names + `"kind":"binary_legs","carry":` + carry + `}`)
	}
	withLeg := func(legJSON string) string {
		return withCarry(`{"` + key + `":` + legJSON + `}`)
	}
	withName := func(name string) string {
		return entry(`{"name":` + name + `,"saved_structure_id":"` + savedTree + `","kind":"binary_legs","carry":{}}`)
	}
	withSaved := func(saved string) string {
		return entry(`{"name":"primary","saved_structure_id":` + saved + `,"kind":"binary_legs","carry":{}}`)
	}
	const primary = `structure "` + id + `"`
	const atKey = primary + ` key "` + key + `"`
	cases := []struct{ name, raw, want string }{
		{"JSON null", `null`, "envelope is null"},
		{"JSON null with whitespace", ` null `, "envelope is null"},
		{"an array", `[]`, "envelope is not a JSON object"},
		{"a number", `1`, "envelope is not a JSON object"},
		{"whitespace only", `   `, "envelope is not a JSON object"},
		{"whitespace only with a newline and a tab", "\n\t ", "envelope is not a JSON object"},
		{"truncated", `{"v":2,"structures":{}`, "envelope is not a JSON object"},
		{"a member value that is not JSON", `{"v":}`, `envelope member "v": `},
		{"trailing data", `{"v":2,"structures":{}} {}`, "envelope has data after the object"},
		{"v missing", `{"structures":{}}`, `envelope field "v" is missing or null`},
		{"v null", `{"v":null,"structures":{}}`, `envelope field "v" is missing or null`},
		{"v 0", `{"v":0,"structures":{}}`, "version 0 has no decoder"},
		{"v 3", `{"v":3,"structures":{}}`, "version 3 has no decoder"},
		{"v a string", `{"v":"2","structures":{}}`, "v is not an integer"},
		{"structures missing", `{"v":2}`, `envelope field "structures" is missing or null`},
		{"structures null", `{"v":2,"structures":null}`, `envelope field "structures" is missing or null`},
		{"structures an array", `{"v":2,"structures":[]}`, "structures is not a JSON object"},
		{"unknown envelope field", `{"v":2,"structures":{},"extra":1}`, `envelope has unknown field "extra"`},
		{"a name as the key", `{"v":2,"structures":{"primary":{}}}`, `plan structure ID "primary" is not a lowercase hyphenated UUID`},
		{"an all-zero plan structure ID", `{"v":2,"structures":{"00000000-0000-0000-0000-000000000000":{}}}`, "the plan structure ID is all zeros"},
		{"lone surrogate in the plan structure ID", `{"v":2,"structures":{"\ud800":{}}}`, "plan structure ID \"\uFFFD\" is not a lowercase hyphenated UUID"},
		{"entry null", entry(`null`), primary + " is null"},
		{"entry a number", entry(`1`), primary + " is not a JSON object"},
		{"entry an array", entry(`[]`), primary + " is not a JSON object"},
		{"kind missing", entry(`{` + names + `"carry":{}}`), primary + " has no kind"},
		{"kind null", entry(`{` + names + `"kind":null,"carry":{}}`), primary + " has no kind"},
		{"kind a number", entry(`{` + names + `"kind":1,"carry":{}}`), primary + " kind is not a string"},
		{"kind an array", entry(`{` + names + `"kind":["binary_legs"],"carry":{}}`), primary + " kind is not a string"},
		{"kind board_cycles", entry(`{` + names + `"kind":"board_cycles","counts":{}}`), primary + ` has kind "board_cycles"`},
		{"kind unknown", entry(`{` + names + `"kind":"matrix_legs","carry":{}}`), primary + ` has kind "matrix_legs"`},
		{"carry missing", entry(`{` + names + `"kind":"binary_legs"}`), primary + ` field "carry" is missing or null`},
		{"carry null", withCarry(`null`), primary + ` field "carry" is missing or null`},
		{"carry an array", withCarry(`[]`), primary + " carry is not a JSON object"},
		{"unknown entry field", entry(`{` + names + `"kind":"binary_legs","carry":{},"extra":1}`), primary + ` has unknown field "extra"`},
		{"name missing", entry(`{"saved_structure_id":"` + savedTree + `","kind":"binary_legs","carry":{}}`), primary + ` field "name" is missing or null`},
		{"name a number", withName(`1`), primary + " name is not a string"},
		{"empty name", withName(`""`), primary + " name must be non-empty"},
		{"NUL in the name", withName(`"a\u0000b"`), primary + ` name "a\x00b" holds a NUL byte`},
		{"invalid UTF-8 in the name", withName("\"bad\xff\""), "envelope is not valid UTF-8"},
		{"lone surrogate in the name", withName(`"a\ud800"`), primary + " name \"a\uFFFD\" contains U+FFFD"},
		{"saved structure missing", entry(`{"name":"primary","kind":"binary_legs","carry":{}}`), primary + ` field "saved_structure_id" is missing or null`},
		{"saved structure a number", withSaved(`1`), primary + " saved_structure_id is not a string"},
		{"saved structure a name", withSaved(`"primary"`), primary + ` saved_structure_id "primary" is not a UUID`},
		{"saved structure not canonical", withSaved(`"7E000000-0000-4000-8000-000000000001"`), primary + ` saved_structure_id "7E000000-0000-4000-8000-000000000001" is not canonical`},
		{"saved structure all zeros", withSaved(`"00000000-0000-0000-0000-000000000000"`), primary + ` saved_structure_id "00000000-0000-0000-0000-000000000000" is the nil UUID`},
		{"leg null", withLeg(`null`), atKey + " is null"},
		{"leg an array", withLeg(`[]`), atKey + " is not a JSON object"},
		{"leg empty", withLeg(`{}`), atKey + ` field "left" is missing or null`},
		{"left missing", withLeg(`{"right":2}`), atKey + ` field "left" is missing or null`},
		{"right missing", withLeg(`{"left":1}`), atKey + ` field "right" is missing or null`},
		{"left null", withLeg(`{"left":null,"right":2}`), atKey + ` field "left" is missing or null`},
		{"right null", withLeg(`{"left":1,"right":null}`), atKey + ` field "right" is missing or null`},
		{"left a string", withLeg(`{"left":"1","right":2}`), atKey + " left: "},
		{"right a string", withLeg(`{"left":1,"right":"2"}`), atKey + " right: "},
		{"unknown leg field", withLeg(`{"left":1,"right":2,"extra":1}`), atKey + ` has unknown field "extra"`},
		{"non-canonical key", withCarry(`{"AAAAAAAA-1111-1111-1111-111111111111":` + leg + `}`), `key "AAAAAAAA-1111-1111-1111-111111111111" is not canonical`},
		{"non-UUID key", withCarry(`{"nope":` + leg + `}`), `key "nope" is not a UUID`},
		{"lone surrogate in key", withCarry(`{"\ud800":` + leg + `}`), "key \"\uFFFD\" is not a UUID"},
		{"nil UUID key", withCarry(`{"00000000-0000-0000-0000-000000000000":` + leg + `}`), `key "00000000-0000-0000-0000-000000000000" is the nil UUID`},
		{"duplicate envelope field", `{"v":2,"structures":{},"structures":{}}`, `envelope repeats member "structures"`},
		{"duplicate plan structure ID", `{"v":2,"structures":{"` + id + `":{},"` + id + `":{}}}`, `structures repeats member "` + id + `"`},
		{"duplicate entry field", entry(`{` + names + `"kind":"binary_legs","carry":{},"carry":{}}`), primary + ` repeats member "carry"`},
		{"duplicate carry key", withCarry(`{"` + key + `":` + leg + `,"` + key + `":` + leg + `}`), primary + ` carry repeats member "` + key + `"`},
		{"duplicate leg field", withLeg(`{"left":9,"left":1,"right":1}`), atKey + ` repeats member "left"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseCarryForward(json.RawMessage(tc.raw))
			assertRefusalNames(t, err, tc.want)
		})
	}
}

func TestParseCarryForwardRefusesVersion1(t *testing.T) {
	raw := json.RawMessage(`{"v":1,"structures":{"primary":{"kind":"binary_legs","carry":{}}}}`)
	_, err := ParseCarryForward(raw)
	assertRefusalNames(t, err, "version 1 is keyed by structure name, which cannot be matched to a plan structure ID")
}

func TestParseCarryForwardReadsSpacedAndReorderedInput(t *testing.T) {
	raw := json.RawMessage(`{"structures": {"` + string(firstPlanID) + `": {"carry": ` +
		`{"11111111-1111-1111-1111-111111111111": {"right": 2.50, "left": 1.0}}, ` +
		`"kind": "binary_legs", "saved_structure_id": "` + savedTree + `", "name": "primary"}}, "v": 2}`)
	got, err := ParseCarryForward(raw)
	if err != nil {
		t.Fatalf("ParseCarryForward: %v", err)
	}
	assertSameCarryForward(t, got, []CarriedVolume{carriedAs(map[string]LegVolumesDTO{
		"11111111-1111-1111-1111-111111111111": {Left: dec.MustParse("1"), Right: dec.MustParse("2.5")},
	})})
}

func TestParseCarryForwardReportsTheFirstBadEntryInSortedOrder(t *testing.T) {
	entry := func(legs string) string {
		return `{"name":"primary","saved_structure_id":"` + savedTree + `","kind":"binary_legs","carry":{` + legs + `}}`
	}
	const leg = `{"left":1,"right":1}`
	raw := json.RawMessage(`{"v":2,"structures":{` +
		`"` + string(secondPlanID) + `":` + entry(`"zzz":`+leg) + `,` +
		`"` + string(firstPlanID) + `":` + entry(`"yyy":`+leg+`,"bbb":`+leg) + `}}`)
	for range 20 {
		_, err := ParseCarryForward(raw)
		assertRefusalNames(t, err, `structure "`+string(firstPlanID)+`" key "bbb"`)
	}
}
