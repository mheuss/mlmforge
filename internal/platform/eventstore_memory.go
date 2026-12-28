package platform

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// ErrEmptyAppend is returned when Append is called with an empty events slice.
var ErrEmptyAppend = errors.New("eventstore: cannot append zero events")

// ErrInvalidStreamName is returned when a stream name is refused. Use errors.Is
// to check for this error.
var ErrInvalidStreamName = errors.New("eventstore: invalid stream name")

// ErrInvalidEvent is returned when ValidateNewEvent refuses an event. Use
// errors.Is to check for this error.
var ErrInvalidEvent = errors.New("eventstore: invalid event")

// ValidateStreamName checks that a stream name is valid UTF-8 with no NUL
// byte, in {category}-{id} form. The category is the part before the first
// hyphen, and both parts must be non-empty.
func ValidateStreamName(stream string) error {
	if stream == "" {
		return fmt.Errorf("%w: must not be empty", ErrInvalidStreamName)
	}
	if problem := TextProblem(stream); problem != "" {
		return fmt.Errorf("%w: %q %s", ErrInvalidStreamName, stream, problem)
	}
	cat, id, ok := strings.Cut(stream, "-")
	if !ok {
		return fmt.Errorf("%w: %q missing category-id separator '-'", ErrInvalidStreamName, stream)
	}
	if cat == "" {
		return fmt.Errorf("%w: %q has empty category", ErrInvalidStreamName, stream)
	}
	if id == "" {
		return fmt.Errorf("%w: %q has empty id", ErrInvalidStreamName, stream)
	}
	return nil
}

// validateCategory checks that a category is storable text.
func validateCategory(category string) error {
	if problem := TextProblem(category); problem != "" {
		return fmt.Errorf("eventstore: category %q %s", category, problem)
	}
	return nil
}

// MaxJSONFieldBytes is the most bytes a Payload or Metadata may hold.
const MaxJSONFieldBytes = 33554432

// decimalTextLimit is the most bytes an event's numbers may take written as plain decimals, Payload and Metadata together.
const decimalTextLimit = 67108864

// ValidateNewEvent checks that a NewEvent's fields are present and storable.
// Returns an error describing the first field that fails.
func ValidateNewEvent(e NewEvent, index int) error {
	if e.ID == "" {
		return fmt.Errorf("%w: event at index %d has empty ID", ErrInvalidEvent, index)
	}
	if e.Type == "" {
		return fmt.Errorf("%w: event at index %d has empty Type", ErrInvalidEvent, index)
	}
	if problem := TextProblem(e.Type); problem != "" {
		return fmt.Errorf("%w: event at index %d has Type %q, which %s", ErrInvalidEvent, index, e.Type, problem)
	}
	if problem := claimKeyProblem(e.ClaimKey); problem != "" {
		return fmt.Errorf("%w: event at index %d has ClaimKey %q, which %s", ErrInvalidEvent, index, e.ClaimKey, problem)
	}
	if e.Payload == nil {
		return fmt.Errorf("%w: event at index %d has nil Payload", ErrInvalidEvent, index)
	}
	if len(e.Payload) > MaxJSONFieldBytes {
		return fmt.Errorf("%w: event at index %d has Payload of %d bytes, over the limit of %d",
			ErrInvalidEvent, index, len(e.Payload), MaxJSONFieldBytes)
	}
	problem, decimalText := jsonbProblem(e.Payload)
	if problem != "" {
		return fmt.Errorf("%w: event at index %d has Payload that %s", ErrInvalidEvent, index, problem)
	}
	if e.Metadata != nil {
		if len(e.Metadata) > MaxJSONFieldBytes {
			return fmt.Errorf("%w: event at index %d has Metadata of %d bytes, over the limit of %d",
				ErrInvalidEvent, index, len(e.Metadata), MaxJSONFieldBytes)
		}
		problem, metadataText := jsonbProblem(e.Metadata)
		if problem != "" {
			return fmt.Errorf("%w: event at index %d has Metadata that %s", ErrInvalidEvent, index, problem)
		}
		decimalText += metadataText
	}
	if decimalText > decimalTextLimit {
		return fmt.Errorf("%w: event at index %d has numbers that take %d bytes written as plain decimals, Payload and Metadata together, over the limit of %d",
			ErrInvalidEvent, index, decimalText, decimalTextLimit)
	}
	return nil
}

// jsonbProblem describes why raw is refused for storage, or returns "".
// When it returns "", it also returns the bytes raw's numbers take written as plain decimals.
func jsonbProblem(raw []byte) (string, int64) {
	if len(raw) == 0 {
		return "is empty", 0
	}
	if !utf8.Valid(raw) {
		return fmt.Sprintf("is not valid UTF-8 at byte %d", firstInvalidUTF8(raw)), 0
	}
	if !json.Valid(raw) {
		var v json.RawMessage
		var se *json.SyntaxError
		if err := json.Unmarshal(raw, &v); errors.As(err, &se) {
			return fmt.Sprintf("encoding/json refused: %s (offset %d)", se, se.Offset), 0
		}
		return "encoding/json refused", 0
	}
	// Valid JSON holds a backslash only inside a string, where it starts an
	// escape. Skipping each two-byte escape whole keeps an escaped backslash
	// followed by u0000 from reading as a NUL escape.
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		r, ok := unicodeEscapeAt(raw, i)
		if !ok {
			i++
			continue
		}
		switch {
		case r == 0:
			return fmt.Sprintf(`holds a \u0000 escape at byte %d`, i), 0
		case utf16.IsSurrogate(r):
			lo, ok := unicodeEscapeAt(raw, i+6)
			if !ok || utf16.DecodeRune(r, lo) == utf8.RuneError {
				return fmt.Sprintf("holds an unpaired surrogate escape at byte %d", i), 0
			}
			i += 6
		}
		i += 5
	}
	return numbersProblem(raw)
}

const (
	numericExponentLimit = 1073741823
	numericScaleLimit    = 16383
	numericLeadLimit     = 131071
	maxExponentDigits    = 10
)

var exponentBeyondLimit = fmt.Sprintf("whose exponent is beyond %d in absolute value", numericExponentLimit)

// numbersProblem describes the first number in raw that is outside the numeric limits, or returns "".
// When it returns "", it also returns the bytes raw's numbers take written as plain decimals.
func numbersProblem(raw []byte) (string, int64) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var total int64
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return "", total
		}
		if err != nil {
			return fmt.Sprintf("json.Decoder refused: %s", err), 0
		}
		number, ok := tok.(json.Number)
		if !ok {
			continue
		}
		problem, text := numberProblem(string(number))
		if problem != "" {
			return fmt.Sprintf("holds a number at byte %d %s", dec.InputOffset()-int64(len(number)), problem), 0
		}
		total += text
	}
}

// numberProblem describes why the JSON number literal lit is outside the numeric limits, or returns "".
// When it returns "", it also returns the bytes lit takes written as a plain decimal.
func numberProblem(lit string) (string, int64) {
	mantissa := strings.TrimPrefix(lit, "-")
	var exponent int64
	if i := strings.IndexAny(mantissa, "eE"); i >= 0 {
		expText := mantissa[i+1:]
		negative := strings.HasPrefix(expText, "-")
		expDigits := strings.TrimLeft(strings.TrimLeft(expText, "+-"), "0")
		if len(expDigits) > maxExponentDigits {
			return exponentBeyondLimit, 0
		}
		for _, d := range expDigits {
			exponent = exponent*10 + int64(d-'0')
		}
		if negative {
			exponent = -exponent
		}
		mantissa = mantissa[:i]
	}
	if exponent > numericExponentLimit || exponent < -numericExponentLimit {
		return exponentBeyondLimit, 0
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	scale := int64(len(fraction)) - exponent
	if scale > numericScaleLimit {
		return fmt.Sprintf("with %d digits after the decimal point once its exponent is applied, over %d", scale, numericScaleLimit), 0
	}
	var fractionText int64
	if scale > 0 {
		fractionText = 1 + scale
	}
	digits := whole + fraction
	first := strings.IndexFunc(digits, func(r rune) bool { return r != '0' })
	if first < 0 {
		return "", 1 + fractionText
	}
	lead := int64(len(whole)-1-first) + exponent
	if lead > numericLeadLimit {
		return fmt.Sprintf("whose first significant digit is at 10^%d, over 10^%d", lead, numericLeadLimit), 0
	}
	text := 1 + fractionText
	if lead > 0 {
		text += lead
	}
	if strings.HasPrefix(lit, "-") {
		text++
	}
	return "", text
}

// firstInvalidUTF8 returns the offset of the first byte that starts no valid UTF-8 sequence.
func firstInvalidUTF8(b []byte) int {
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && size == 1 {
			return i
		}
		i += size
	}
	return len(b)
}

// unicodeEscapeAt reads the six-byte unicode escape that starts at raw[i].
func unicodeEscapeAt(raw []byte, i int) (rune, bool) {
	if i+6 > len(raw) || raw[i] != '\\' || raw[i+1] != 'u' {
		return 0, false
	}
	var b [2]byte
	if _, err := hex.Decode(b[:], raw[i+2:i+6]); err != nil {
		return 0, false
	}
	return rune(b[0])<<8 | rune(b[1]), true
}

// Compile-time check: MemoryEventStore implements EventStore.
var _ EventStore = (*MemoryEventStore)(nil)

// Compile-time check: MemoryEventStore implements DeliverySource.
var _ DeliverySource = (*MemoryEventStore)(nil)

// MemoryEventStore is an in-memory EventStore for testing. Not persistent.
type MemoryEventStore struct {
	mu      sync.RWMutex
	streams map[string][]Event
	global  []Event
	ids     map[string]int    // each event's index in global
	claims  map[string]string // the stream that holds each claim key
}

// NewMemoryEventStore creates an empty in-memory event store.
func NewMemoryEventStore() *MemoryEventStore {
	return &MemoryEventStore{
		streams: make(map[string][]Event),
		ids:     make(map[string]int),
		claims:  make(map[string]string),
	}
}

// Append writes events to a stream atomically with optimistic concurrency.
func (m *MemoryEventStore) Append(ctx context.Context, stream string, expectedVersion int64, events []NewEvent) error {
	if err := ValidateStreamName(stream); err != nil {
		return err
	}
	if len(events) == 0 {
		return ErrEmptyAppend
	}
	for i, e := range events {
		if err := ValidateNewEvent(e, i); err != nil {
			return err
		}
	}
	claim, err := claimKeyOf(events)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	current := int64(len(m.streams[stream]))

	if expectedVersion >= 0 && expectedVersion != current {
		return &ConcurrencyError{
			Stream:          stream,
			ExpectedVersion: expectedVersion,
			ActualVersion:   current,
		}
	}

	if holder, held := m.claims[claim]; held && holder != stream {
		return &ClaimTakenError{Key: claim, Stream: holder}
	}

	ids := make([]string, len(events))
	batch := make(map[string]struct{}, len(events))
	for i, ne := range events {
		id, ok := CanonicalUUID(ne.ID)
		if !ok {
			return fmt.Errorf("eventstore: event at index %d has ID %q, which does not parse as a UUID", i, ne.ID)
		}
		if _, ok := m.ids[id]; ok {
			return &DuplicateEventIDError{Index: i, EventID: ne.ID}
		}
		if _, ok := batch[id]; ok {
			return &DuplicateEventIDError{Index: i, EventID: ne.ID}
		}
		batch[id] = struct{}{}
		ids[i] = id
	}

	if claim != "" {
		m.claims[claim] = stream
	}
	now := time.Now()
	for i, ne := range events {
		version := current + int64(i) + 1
		evt := Event{
			ID:             ids[i],
			Stream:         stream,
			Type:           ne.Type,
			Version:        version,
			GlobalPosition: int64(len(m.global)) + 1,
			Payload:        bytes.Clone(ne.Payload),
			Metadata:       bytes.Clone(ne.Metadata),
			Timestamp:      now,
		}
		m.streams[stream] = append(m.streams[stream], evt)
		m.ids[ids[i]] = len(m.global)
		m.global = append(m.global, evt)
	}

	return nil
}

// ReadStream returns events from a single stream starting at fromVersion.
// Pass limit=0 to read all matching events.
func (m *MemoryEventStore) ReadStream(ctx context.Context, stream string, fromVersion int64, limit int64) ([]Event, error) {
	if err := ValidateStreamName(stream); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	events := m.streams[stream]
	if fromVersion < 1 {
		fromVersion = 1
	}
	startIdx := int(fromVersion - 1)
	if startIdx >= len(events) {
		return nil, nil
	}
	result := make([]Event, len(events)-startIdx)
	copy(result, events[startIdx:])
	if limit > 0 && int64(len(result)) > limit {
		result = result[:limit]
	}
	cloneEventBytes(result)
	return result, nil
}

// ReadLastEvent returns the stream's last event, or nil for an empty stream.
func (m *MemoryEventStore) ReadLastEvent(ctx context.Context, stream string) (*Event, error) {
	if err := ValidateStreamName(stream); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	events := m.streams[stream]
	if len(events) == 0 {
		return nil, nil
	}
	last := events[len(events)-1]
	last.Payload = bytes.Clone(last.Payload)
	last.Metadata = bytes.Clone(last.Metadata)
	return &last, nil
}

// ReadEvent returns the event with an ID, or nil when no event has that ID.
func (m *MemoryEventStore) ReadEvent(ctx context.Context, id string) (*Event, error) {
	canonical, err := canonicalEventID(id)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	i, ok := m.ids[canonical]
	if !ok {
		return nil, nil
	}
	event := m.global[i]
	event.Payload = bytes.Clone(event.Payload)
	event.Metadata = bytes.Clone(event.Metadata)
	return &event, nil
}

// ReadCategory returns events across all streams matching a category prefix.
// Category is the part before the first hyphen, matching PostgreSQL's
// split_part(stream, '-', 1). Pass limit=0 to read all matching events.
func (m *MemoryEventStore) ReadCategory(ctx context.Context, category string, afterPosition int64, limit int64) ([]Event, error) {
	if err := validateCategory(category); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	var result []Event
	for _, e := range m.global {
		if e.GlobalPosition > afterPosition && categoryOf(e.Stream) == category {
			result = append(result, e)
		}
	}
	if limit > 0 && int64(len(result)) > limit {
		result = result[:limit]
	}
	cloneEventBytes(result)
	return result, nil
}

// SafePosition returns the highest global position.
func (m *MemoryEventStore) SafePosition(ctx context.Context) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return int64(len(m.global)), nil
}

// ReadRange returns events in any of categories, in a range of global positions.
// Pass limit=0 to read all matching events.
func (m *MemoryEventStore) ReadRange(ctx context.Context, categories []string, after, upTo, limit int64) ([]Event, error) {
	for _, category := range categories {
		if err := validateCategory(category); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	var result []Event
	for _, e := range m.global {
		if limit > 0 && int64(len(result)) == limit {
			break
		}
		if e.GlobalPosition > after && e.GlobalPosition <= upTo && slices.Contains(categories, categoryOf(e.Stream)) {
			result = append(result, e)
		}
	}
	cloneEventBytes(result)
	return result, nil
}

// cloneEventBytes gives each event its own copy of Payload and Metadata.
func cloneEventBytes(events []Event) {
	for i := range events {
		events[i].Payload = bytes.Clone(events[i].Payload)
		events[i].Metadata = bytes.Clone(events[i].Metadata)
	}
}

// categoryOf extracts the category from a stream name. The category is the
// part before the first hyphen, matching PostgreSQL's split_part(stream, '-', 1).
func categoryOf(stream string) string {
	cat, _, _ := strings.Cut(stream, "-")
	return cat
}
