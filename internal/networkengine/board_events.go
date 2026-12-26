package networkengine

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// Board plan event types.
const (
	EventTypeBoardCreated       = "board.created"
	EventTypeBoardChanged       = "board.changed"
	EventTypeBoardEventRejected = "board.event_rejected"
)

// boardNoun is the word messages use for a board plan.
const boardNoun structureNoun = "board"

// boardSnapshotType is the type a board plan's snapshots record.
const boardSnapshotType = "board_plan"

// BoardStreamName returns the name of a board plan's event stream.
func BoardStreamName(structureID string) string { return boardNoun.stream(structureID) }

// boardSchema is the schema number created and changed payloads carry.
const boardSchema = 1

// Operations a board.changed payload names.
const (
	BoardOperationJoin     = "join"
	BoardOperationLeave    = "leave"
	BoardOperationCompress = "compress"
	BoardOperationDissolve = "dissolve"
	BoardOperationCycleOne = "cycle_one"
)

var boardOperations = map[string]bool{BoardOperationJoin: true, BoardOperationLeave: true, BoardOperationCompress: true,
	BoardOperationDissolve: true, BoardOperationCycleOne: true}

// boardPlanSettings are what a board plan's first event records.
type boardPlanSettings struct {
	Width             uint8
	Height            uint8
	Rules             BoardSettings
	MaxSeatsPerPerson uint8
	SponsorTreeID     string
	FirstBoardID      string
	CreatedAt         int64 // Unix seconds
}

// BoardPlanCreatedPayload is the payload of a board.created event.
type BoardPlanCreatedPayload struct {
	Schema            int       `json:"schema"`
	StructureID       string    `json:"structure_id"`
	Width             uint8     `json:"width"`
	Height            uint8     `json:"height"`
	ReEntryEnabled    *bool     `json:"re_entry_enabled"` // nil when the event leaves it out
	ReEntryPosition   string    `json:"re_entry_position"`
	MaxCascadeDepth   uint32    `json:"max_cascade_depth"`
	MaxSeatsPerPerson uint8     `json:"max_seats_per_person"`
	SponsorTreeID     string    `json:"sponsor_tree_id"`
	FirstBoardID      string    `json:"first_board_id"`
	CreatedAt         time.Time `json:"created_at"`
}

// BoardPlanChangedPayload is the payload of a board.changed event.
type BoardPlanChangedPayload struct {
	Schema      int                `json:"schema"`
	StructureID string             `json:"structure_id"`
	ChangedAt   time.Time          `json:"changed_at"`
	Policy      string             `json:"policy"`
	Operation   string             `json:"operation"`
	Steps       []BoardStep        `json:"steps"`
	Cycles      []BoardCycle       `json:"cycles"`
	Joined      *BoardJoined       `json:"joined,omitempty"` // set for a join
	Request     BoardChangeRequest `json:"request"`
}

// BoardChangeRequest is what the caller asked for.
type BoardChangeRequest struct {
	UserID  string   `json:"user_id,omitempty"`  // who joins or leaves
	UserIDs []string `json:"user_ids,omitempty"` // who is compressed out
	BoardID string   `json:"board_id,omitempty"` // the board to dissolve
}

// BoardEventRejectedPayload is the payload of a board.event_rejected event. It
// names the event before it in the stream.
type BoardEventRejectedPayload struct {
	StructureID     string `json:"structure_id"`
	RejectedEventID string `json:"rejected_event_id"`
	RejectedVersion int64  `json:"rejected_version"`
	RejectedType    string `json:"rejected_type"`
	Reason          string `json:"reason"`
}

func newBoardPlanCreated(structureID string, s boardPlanSettings) BoardPlanCreatedPayload {
	return BoardPlanCreatedPayload{Schema: boardSchema, StructureID: structureID, Width: s.Width, Height: s.Height,
		ReEntryEnabled: &s.Rules.ReEntryEnabled, ReEntryPosition: s.Rules.ReEntryPosition, MaxCascadeDepth: s.Rules.MaxCascadeDepth,
		MaxSeatsPerPerson: s.MaxSeatsPerPerson, SponsorTreeID: s.SponsorTreeID, FirstBoardID: s.FirstBoardID,
		CreatedAt: time.Unix(s.CreatedAt, 0).UTC()}
}

// settings returns the settings the event records.
func (p BoardPlanCreatedPayload) settings() boardPlanSettings {
	return boardPlanSettings{Width: p.Width, Height: p.Height,
		Rules:             BoardSettings{ReEntryEnabled: *p.ReEntryEnabled, ReEntryPosition: p.ReEntryPosition, MaxCascadeDepth: p.MaxCascadeDepth},
		MaxSeatsPerPerson: p.MaxSeatsPerPerson, SponsorTreeID: p.SponsorTreeID, FirstBoardID: p.FirstBoardID, CreatedAt: p.CreatedAt.Unix()}
}

// change returns the change the event records.
func (p BoardPlanChangedPayload) change() BoardChange {
	return BoardChange{Steps: p.Steps, Cycles: p.Cycles, Joined: p.Joined}
}

// maxBoardCascadeDepth is the highest max_cascade_depth a board plan can have.
const maxBoardCascadeDepth = 1000

// checkBoardPlanSettings refuses settings that a board plan cannot have.
func checkBoardPlanSettings(s boardPlanSettings) error {
	switch {
	case s.Width < 2 || s.Width > 5:
		return fmt.Errorf("width is %d; it can be 2 to 5", s.Width)
	case s.Height < 1 || s.Height > 4:
		return fmt.Errorf("height is %d; it can be 1 to 4", s.Height)
	case s.Rules.MaxCascadeDepth > maxBoardCascadeDepth:
		return fmt.Errorf("max_cascade_depth is %d; the limit is %d", s.Rules.MaxCascadeDepth, maxBoardCascadeDepth)
	case s.MaxSeatsPerPerson != 1:
		return fmt.Errorf("max_seats_per_person is %d; only 1 is allowed", s.MaxSeatsPerPerson)
	}
	_, err := resolveBoardPolicy(s.Rules)
	return err
}

// readBoardPlanCreated decodes a created event, and refuses one that is not
// version 1 of its own stream or does not record settings this code knows.
func readBoardPlanCreated(ev platform.Event) (BoardPlanCreatedPayload, error) {
	var p BoardPlanCreatedPayload
	if err := decodeBoardEvent(ev, &p, &p.StructureID); err != nil {
		return p, err
	}
	var problem error
	switch {
	case ev.Version != 1:
		problem = fmt.Errorf("is at version %d, not 1", ev.Version)
	case p.Schema != boardSchema:
		problem = fmt.Errorf("has schema %d, not %d", p.Schema, boardSchema)
	case p.ReEntryEnabled == nil:
		problem = errors.New("has no re_entry_enabled")
	case p.CreatedAt.IsZero():
		problem = errors.New("has no created_at")
	case !isCanonicalUUID(p.SponsorTreeID):
		problem = fmt.Errorf("names sponsor_tree_id %q, which is nil or not a canonical UUID", p.SponsorTreeID)
	case !isCanonicalUUID(p.FirstBoardID):
		problem = fmt.Errorf("names first_board_id %q, which is nil or not a canonical UUID", p.FirstBoardID)
	default:
		if err := checkBoardPlanSettings(p.settings()); err != nil {
			problem = fmt.Errorf("has settings a board plan cannot have: %w", err)
		}
	}
	if problem != nil {
		return p, fmt.Errorf("event %s (%s): %w", ev.ID, ev.Type, problem)
	}
	return p, nil
}

// readBoardPlanChanged decodes a changed event, and refuses a malformed one.
// It leaves Policy and Request empty.
func readBoardPlanChanged(ev platform.Event) (BoardPlanChangedPayload, error) {
	var p BoardPlanChangedPayload
	// Policy and Request stay undecoded, so no value of theirs can stop a replay.
	stored := struct {
		*BoardPlanChangedPayload
		Steps   []json.RawMessage `json:"steps"`
		Policy  json.RawMessage   `json:"policy"`
		Request json.RawMessage   `json:"request"`
	}{BoardPlanChangedPayload: &p}
	if err := decodeBoardEvent(ev, &stored, &p.StructureID); err != nil {
		return p, err
	}
	var problem error
	switch {
	case p.Schema != boardSchema:
		problem = fmt.Errorf("has schema %d, not %d", p.Schema, boardSchema)
	case p.ChangedAt.IsZero():
		problem = errors.New("has no changed_at")
	case len(stored.Steps) == 0:
		problem = errors.New("has no steps")
	case p.Joined != nil && p.Joined.SponsorID != nil && !isCanonicalUUID(*p.Joined.SponsorID):
		problem = fmt.Errorf("joined names sponsor_id %q, which is nil or not a canonical UUID", *p.Joined.SponsorID)
	default:
		if p.Steps, problem = readBoardSteps(stored.Steps); problem == nil {
			problem = checkBoardChangeRecord(p.Operation, p.change())
		}
	}
	if problem != nil {
		return p, fmt.Errorf("event %s (%s): %w", ev.ID, ev.Type, problem)
	}
	return p, nil
}

// readBoardSteps decodes steps, and refuses a malformed one.
func readBoardSteps(raw []json.RawMessage) ([]BoardStep, error) {
	steps := make([]BoardStep, len(raw))
	for i := range raw {
		if err := json.Unmarshal(raw[i], &steps[i]); err != nil {
			return nil, fmt.Errorf("step %d: %w", i, err)
		}
	}
	return steps, checkBoardStepIDs(steps)
}

// checkBoardStepIDs refuses a step that names an ID that is nil or not a canonical UUID, and a split with no new boards.
func checkBoardStepIDs(steps []BoardStep) error {
	for i, step := range steps {
		ids := append([]string{step.BoardID}, step.UserIDs...)
		switch step.Kind {
		case BoardStepSeat, BoardStepUnseat:
			ids = append(ids, step.UserID)
		case BoardStepSplit:
			if len(step.NewBoards) == 0 {
				return fmt.Errorf("step %d (%s) has no new boards", i, step.Kind)
			}
			ids = append(ids, step.CycledUserID)
			for _, b := range step.NewBoards {
				ids = append(append(ids, b.BoardID), b.UserIDs...)
			}
		}
		for _, id := range ids {
			if !isCanonicalUUID(id) {
				return fmt.Errorf("step %d (%s) names %q, which is nil or not a canonical UUID", i, step.Kind, id)
			}
		}
	}
	return nil
}

func isCanonicalUUID(id string) bool {
	canonical, ok := platform.CanonicalUUID(id)
	return ok && canonical == id && id != uuid.Nil.String()
}

// checkBoardChangeRecord refuses a change whose steps, cycles or joiner do not fit its operation or each other.
func checkBoardChangeRecord(operation string, c BoardChange) error {
	if !boardOperations[operation] {
		return fmt.Errorf("operation %q is unknown", operation)
	}
	lastSeat := map[string]int{} // the last step that seats each person
	var splits []int
	for i, step := range c.Steps {
		switch step.Kind {
		case BoardStepSeat:
			lastSeat[step.UserID] = i
		case BoardStepSplit:
			splits = append(splits, i)
		}
		unseats := operation == BoardOperationLeave || operation == BoardOperationCompress
		if (step.Kind == BoardStepUnseat && !unseats) || (step.Kind == BoardStepDissolve && operation != BoardOperationDissolve) {
			return fmt.Errorf("step %d (%s) is not one that operation %q makes", i, step.Kind, operation)
		}
	}
	if len(splits) != len(c.Cycles) {
		return fmt.Errorf("the steps split %d boards; cycles has %d entries", len(splits), len(c.Cycles))
	}
	for n, at := range splits {
		if err := checkBoardCycle(c.Steps, at, c.Cycles[n], lastSeat); err != nil {
			return fmt.Errorf("cycles entry %d %w", n, err)
		}
	}
	if (operation == BoardOperationJoin) != (c.Joined != nil) {
		return fmt.Errorf("operation %q; joined is set: %t", operation, c.Joined != nil)
	}
	if c.Joined != nil {
		if _, seated := lastSeat[c.Joined.UserID]; !seated {
			return fmt.Errorf("joined names %s, who has no seat step", c.Joined.UserID)
		}
	}
	return nil
}

// checkBoardCycle refuses an entry that does not match the split at step at, or the steps after it.
func checkBoardCycle(steps []BoardStep, at int, c BoardCycle, lastSeat map[string]int) error {
	split := steps[at]
	if c.BoardID != split.BoardID || c.UserID != split.CycledUserID {
		return fmt.Errorf("names board %s and person %s; step %d splits board %s and cycles %s",
			c.BoardID, c.UserID, at, split.BoardID, split.CycledUserID)
	}
	var returned *string // the board the next step seats the cycled person on
	if at+1 < len(steps) && steps[at+1].Kind == BoardStepSeat && steps[at+1].UserID == c.UserID {
		returned = &steps[at+1].BoardID
	}
	seat, seated := lastSeat[c.UserID]
	switch c.Outcome {
	case CycledMemberReentered:
		if returned == nil {
			return fmt.Errorf("says %s returned to board %s; no step right after the split seats them",
				c.UserID, printed(c.ReEntryBoardID))
		}
		if c.ReEntryBoardID == nil || *c.ReEntryBoardID != *returned {
			return fmt.Errorf("says %s returned to board %s; the step after the split seats them on board %s",
				c.UserID, printed(c.ReEntryBoardID), *returned)
		}
	case CycledMemberFinished:
		if c.ReEntryBoardID != nil || (seated && seat > at) {
			return fmt.Errorf("says %s finished, with re_entry_board_id %s; a later step seats them: %t",
				c.UserID, printed(c.ReEntryBoardID), seated && seat > at)
		}
	default:
		return fmt.Errorf("has outcome %q", c.Outcome)
	}
	return nil
}

// printed returns the text s points to, or "null".
func printed(s *string) string {
	if s == nil {
		return "null"
	}
	return *s
}

// rejected returns the event the rejection names.
func (p BoardEventRejectedPayload) rejected() rejectedEvent {
	return rejectedEvent{id: p.RejectedEventID, version: p.RejectedVersion, eventType: p.RejectedType}
}

// readBoardRejection decodes a rejection, and refuses one that names another board plan.
func readBoardRejection(ev platform.Event) (BoardEventRejectedPayload, error) {
	var p BoardEventRejectedPayload
	err := decodeBoardEvent(ev, &p, &p.StructureID)
	return p, err
}

// decodeBoardEvent decodes ev into payload, and refuses it when structureID
// then names a board plan other than the one whose stream holds ev.
func decodeBoardEvent(ev platform.Event, payload any, structureID *string) error {
	if err := json.Unmarshal(ev.Payload, payload); err != nil {
		return fmt.Errorf("unmarshal the payload of event %s (%s): %w", ev.ID, ev.Type, err)
	}
	if BoardStreamName(*structureID) != ev.Stream {
		return fmt.Errorf("event %s (%s) in stream %s names structure_id %q", ev.ID, ev.Type, ev.Stream, *structureID)
	}
	return nil
}
