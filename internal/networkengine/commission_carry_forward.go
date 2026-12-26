package networkengine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// carryForwardVersion tags every carry_forward envelope this package writes.
const carryForwardVersion = 2

// kindBinaryLegs tags a structure entry that holds binary leg volumes.
//
// The string is persisted. Changing it orphans every row that carries the old
// value.
const kindBinaryLegs = "binary_legs"

// carryForwardEnvelope is the stored carry_forward object.
type carryForwardEnvelope struct {
	V          int                                        `json:"v"`
	Structures map[config.PlanStructureID]binaryLegsCarry `json:"structures"`
}

// binaryLegsCarry is the stored form of a CarriedVolume, without its plan
// structure ID.
type binaryLegsCarry struct {
	Name             string                     `json:"name"`
	SavedStructureID uuid.UUID                  `json:"saved_structure_id"`
	Kind             string                     `json:"kind"`
	Carry            map[string]legVolumesCarry `json:"carry"`
}

// legVolumesCarry is the stored form of one position's leg volumes.
type legVolumesCarry struct {
	Left  dec.Amount `json:"left"`
	Right dec.Amount `json:"right"`
}

// CarriedVolume is the leg volume that one binary plan structure carries, by
// position UUID, and the saved structure the volume was earned on.
type CarriedVolume struct {
	PlanStructureID  config.PlanStructureID
	Name             string
	SavedStructureID uuid.UUID
	Legs             map[string]LegVolumesDTO
}

// CarryForwardFrom builds the stored carry_forward envelope. With no entries it
// returns nil.
func CarryForwardFrom(carried []CarriedVolume) (json.RawMessage, error) {
	if len(carried) == 0 {
		return nil, nil
	}
	env := carryForwardEnvelope{
		V:          carryForwardVersion,
		Structures: make(map[config.PlanStructureID]binaryLegsCarry, len(carried)),
	}
	for _, c := range carried {
		entry, err := storedCarry(c)
		if err != nil {
			return nil, err
		}
		if first, ok := env.Structures[c.PlanStructureID]; ok {
			return nil, fmt.Errorf("carry_forward: entries %q and %q have the same plan structure ID, %q", first.Name, c.Name, c.PlanStructureID)
		}
		env.Structures[c.PlanStructureID] = entry
	}
	out, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("carry_forward: marshal: %w", err)
	}
	return out, nil
}

// storedCarry checks c and returns its stored form.
func storedCarry(c CarriedVolume) (binaryLegsCarry, error) {
	entry, err := binaryLegsFrom(c)
	if err != nil {
		return binaryLegsCarry{}, fmt.Errorf("carry_forward: %w", err)
	}
	return entry, nil
}

// binaryLegsFrom checks c and returns its stored form. Its errors do not name the
// stored field.
func binaryLegsFrom(c CarriedVolume) (binaryLegsCarry, error) {
	if _, err := planStructureUUID(c.PlanStructureID); err != nil {
		return binaryLegsCarry{}, fmt.Errorf("entry %q: %w", c.Name, err)
	}
	what := carryEntryLabel(c.PlanStructureID)
	if err := checkCarryStructureName(what, c.Name); err != nil {
		return binaryLegsCarry{}, err
	}
	if c.SavedStructureID == uuid.Nil {
		return binaryLegsCarry{}, fmt.Errorf("%s saved_structure_id is the nil UUID", what)
	}
	carry := make(map[string]legVolumesCarry, len(c.Legs))
	for _, key := range slices.Sorted(maps.Keys(c.Legs)) {
		if err := checkCarryUUID(what+" key", key); err != nil {
			return binaryLegsCarry{}, err
		}
		leg := c.Legs[key]
		if err := checkCarryAmount(what, key, "left", leg.Left); err != nil {
			return binaryLegsCarry{}, err
		}
		if err := checkCarryAmount(what, key, "right", leg.Right); err != nil {
			return binaryLegsCarry{}, err
		}
		carry[key] = legVolumesCarry(leg)
	}
	return binaryLegsCarry{Name: c.Name, SavedStructureID: c.SavedStructureID, Kind: kindBinaryLegs, Carry: carry}, nil
}

// carryEntryLabel names one plan structure's entry in an error.
func carryEntryLabel(id config.PlanStructureID) string {
	return fmt.Sprintf("structure %q", id)
}

// checkCarryStructureName refuses a structure name the envelope cannot carry
// intact.
func checkCarryStructureName(what, name string) error {
	if name == "" {
		return fmt.Errorf("%s name must be non-empty", what)
	}
	// json.Marshal rewrites invalid UTF-8, and jsonb refuses a \u0000 escape.
	if problem := platform.TextProblem(name); problem != "" {
		return fmt.Errorf("%s name %q %s", what, name, problem)
	}
	// encoding/json decodes a lone surrogate escape to U+FFFD with no error.
	if strings.ContainsRune(name, utf8.RuneError) {
		return fmt.Errorf("%s name %q contains U+FFFD", what, name)
	}
	return nil
}

// checkCarryAmount refuses an amount whose canonical text does not parse back.
func checkCarryAmount(what, key, side string, a dec.Amount) error {
	if _, err := dec.Parse(a.String()); err != nil {
		return fmt.Errorf("%s key %q %s: %w", what, key, side, err)
	}
	return nil
}

// checkCarryUUID refuses text that is not a canonical, non-nil UUID.
func checkCarryUUID(what, text string) error {
	id, err := uuid.Parse(text)
	if err != nil {
		return fmt.Errorf("%s %q is not a UUID: %w", what, text, err)
	}
	if id.String() != text {
		return fmt.Errorf("%s %q is not canonical, want %q", what, text, id.String())
	}
	if id == uuid.Nil {
		return fmt.Errorf("%s %q is the nil UUID", what, text)
	}
	return nil
}

// ParseCarryForward reads a stored carry_forward envelope back, in plan
// structure ID order. With no envelope it returns nil.
func ParseCarryForward(raw json.RawMessage) ([]CarriedVolume, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	carried, err := parseCarryEnvelope(raw)
	if err != nil {
		return nil, fmt.Errorf("carry_forward: %w", err)
	}
	return carried, nil
}

// parseCarryEnvelope reads an envelope of any version. Its errors do not name the
// stored field.
func parseCarryEnvelope(raw json.RawMessage) ([]CarriedVolume, error) {
	// encoding/json replaces invalid UTF-8 with U+FFFD and reports no error,
	// which would hide a bad structure name from the name check.
	if !utf8.Valid(raw) {
		return nil, errors.New("envelope is not valid UTF-8")
	}
	envelope, err := decodeCarryObject(raw, "envelope")
	if err != nil {
		return nil, err
	}
	vRaw, ok := envelope["v"]
	if !ok || isJSONNull(vRaw) {
		return nil, errors.New(`envelope field "v" is missing or null`)
	}
	var v int
	if err := json.Unmarshal(vRaw, &v); err != nil {
		return nil, fmt.Errorf("v is not an integer: %w", err)
	}
	switch v {
	case 1:
		return nil, errors.New("version 1 is keyed by structure name, which cannot be matched to a plan structure ID")
	case 2:
		return parseCarryForwardV2(envelope)
	default:
		return nil, fmt.Errorf("version %d has no decoder", v)
	}
}

// parseCarryForwardV2 reads a version 2 envelope.
func parseCarryForwardV2(envelope map[string]json.RawMessage) ([]CarriedVolume, error) {
	if err := requireCarryFields(envelope, "envelope", "v", "structures"); err != nil {
		return nil, err
	}
	structures, err := decodeCarryObject(envelope["structures"], "structures")
	if err != nil {
		return nil, err
	}
	out := make([]CarriedVolume, 0, len(structures))
	for _, id := range slices.Sorted(maps.Keys(structures)) {
		if _, err := planStructureUUID(config.PlanStructureID(id)); err != nil {
			return nil, err
		}
		c, err := parseCarriedVolume(config.PlanStructureID(id), structures[id])
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// parseCarriedVolume reads one structure entry, which must be binary_legs. Its
// errors do not name the stored field.
func parseCarriedVolume(id config.PlanStructureID, raw json.RawMessage) (CarriedVolume, error) {
	what := carryEntryLabel(id)
	entry, err := decodeCarryObject(raw, what)
	if err != nil {
		return CarriedVolume{}, err
	}
	// Kind is read before the field check, so a board_cycles entry reports
	// its kind rather than its counts field.
	kindRaw, ok := entry["kind"]
	if !ok || isJSONNull(kindRaw) {
		return CarriedVolume{}, fmt.Errorf("%s has no kind", what)
	}
	kind, err := decodeCarryString(what+" kind", kindRaw)
	if err != nil {
		return CarriedVolume{}, err
	}
	if kind != kindBinaryLegs {
		return CarriedVolume{}, fmt.Errorf("%s has kind %q, which has no decoder", what, kind)
	}
	if err := requireCarryFields(entry, what, "name", "saved_structure_id", "kind", "carry"); err != nil {
		return CarriedVolume{}, err
	}
	name, err := decodeCarryString(what+" name", entry["name"])
	if err != nil {
		return CarriedVolume{}, err
	}
	if err := checkCarryStructureName(what, name); err != nil {
		return CarriedVolume{}, err
	}
	saved, err := decodeCarryString(what+" saved_structure_id", entry["saved_structure_id"])
	if err != nil {
		return CarriedVolume{}, err
	}
	if err := checkCarryUUID(what+" saved_structure_id", saved); err != nil {
		return CarriedVolume{}, err
	}
	carry, err := decodeCarryObject(entry["carry"], what+" carry")
	if err != nil {
		return CarriedVolume{}, err
	}
	legs := make(map[string]LegVolumesDTO, len(carry))
	for _, key := range slices.Sorted(maps.Keys(carry)) {
		if err := checkCarryUUID(what+" key", key); err != nil {
			return CarriedVolume{}, err
		}
		leg, err := parseLegVolumes(fmt.Sprintf("%s key %q", what, key), carry[key])
		if err != nil {
			return CarriedVolume{}, err
		}
		legs[key] = leg
	}
	return CarriedVolume{PlanStructureID: id, Name: name, SavedStructureID: uuid.MustParse(saved), Legs: legs}, nil
}

// parseLegVolumes reads one stored leg object.
func parseLegVolumes(what string, raw json.RawMessage) (LegVolumesDTO, error) {
	obj, err := decodeCarryObject(raw, what)
	if err != nil {
		return LegVolumesDTO{}, err
	}
	if err := requireCarryFields(obj, what, "left", "right"); err != nil {
		return LegVolumesDTO{}, err
	}
	var leg LegVolumesDTO
	if err := json.Unmarshal(obj["left"], &leg.Left); err != nil {
		return LegVolumesDTO{}, fmt.Errorf("%s left: %w", what, err)
	}
	if err := json.Unmarshal(obj["right"], &leg.Right); err != nil {
		return LegVolumesDTO{}, fmt.Errorf("%s right: %w", what, err)
	}
	return leg, nil
}

// decodeCarryString decodes a JSON string.
func decodeCarryString(what string, raw json.RawMessage) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", fmt.Errorf("%s is not a string: %w", what, err)
	}
	return s, nil
}

// decodeCarryObject decodes exactly one non-null JSON object into its raw
// members, refusing a repeated member name.
func decodeCarryObject(raw json.RawMessage, what string) (map[string]json.RawMessage, error) {
	if isJSONNull(raw) {
		return nil, fmt.Errorf("%s is null, want an object", what)
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	open, err := d.Token()
	if err != nil {
		return nil, fmt.Errorf("%s is not a JSON object: %w", what, err)
	}
	if open != json.Delim('{') {
		return nil, fmt.Errorf("%s is not a JSON object", what)
	}
	// Walked member by member because decoding into a map keeps the last of
	// two repeated names and reports no error.
	obj := make(map[string]json.RawMessage)
	for d.More() {
		tok, err := d.Token()
		if err != nil {
			return nil, fmt.Errorf("%s is not a JSON object: %w", what, err)
		}
		name, ok := tok.(string)
		if !ok {
			return nil, fmt.Errorf("%s is not a JSON object", what)
		}
		if _, dup := obj[name]; dup {
			return nil, fmt.Errorf("%s repeats member %q", what, name)
		}
		var val json.RawMessage
		if err := d.Decode(&val); err != nil {
			return nil, fmt.Errorf("%s member %q: %w", what, name, err)
		}
		obj[name] = val
	}
	if _, err := d.Token(); err != nil {
		return nil, fmt.Errorf("%s is not a JSON object: %w", what, err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s has data after the object", what)
	}
	return obj, nil
}

// requireCarryFields refuses a field outside the named set, and a named field
// that is missing or null.
func requireCarryFields(obj map[string]json.RawMessage, what string, fields ...string) error {
	for _, key := range slices.Sorted(maps.Keys(obj)) {
		if !slices.Contains(fields, key) {
			return fmt.Errorf("%s has unknown field %q", what, key)
		}
	}
	for _, f := range fields {
		if val, ok := obj[f]; !ok || isJSONNull(val) {
			return fmt.Errorf("%s field %q is missing or null", what, f)
		}
	}
	return nil
}

// isJSONNull reports whether raw is the JSON literal null.
func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}
