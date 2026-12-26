package networkengine

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// ActorTypeAdmin is the actor type of a site admin.
const ActorTypeAdmin = "admin"

// Permissions a tree change is asked for under.
const (
	PermissionTreeAddRoot       = "tree.add_root"
	PermissionTreePlace         = "tree.place"
	PermissionTreePlaceFromTank = "tree.place_from_tank"
	PermissionTreeDropFromTank  = "tree.drop_from_tank"
	PermissionTreeRemove        = "tree.remove"
	PermissionTreeMove          = "tree.move"
	PermissionTreeRejectEvent   = "tree.reject_event"
)

// Permissions a streamline change is asked for under.
const (
	PermissionStreamlineCreate       = "streamline.create"
	PermissionStreamlineJoin         = "streamline.join"
	PermissionStreamlineRemove       = "streamline.remove"
	PermissionStreamlineSetAllowance = "streamline.set_allowance"
	PermissionStreamlineRejectEvent  = "streamline.reject_event"
)

// Permissions a board plan change is asked for under.
const (
	PermissionBoardCreate      = "board.create"
	PermissionBoardJoin        = "board.join"
	PermissionBoardLeave       = "board.leave"
	PermissionBoardCompress    = "board.compress"
	PermissionBoardDissolve    = "board.dissolve"
	PermissionBoardCycleOne    = "board.cycle_one"
	PermissionBoardRejectEvent = "board.reject_event"
)

// Actor says who asks for a change, under which permission, and in which
// request.
type Actor struct {
	Type       string
	ID         string
	Verified   bool
	Permission string
	RequestID  string
}

// treeEventMetadata is the stored form of an Actor and a reason.
type treeEventMetadata struct {
	ActorType     string `json:"actor_type"`
	ActorID       string `json:"actor_id"`
	ActorVerified bool   `json:"actor_verified"`
	Permission    string `json:"permission"`
	RequestID     string `json:"request_id"`
	Reason        string `json:"reason,omitempty"`
}

func (m treeEventMetadata) actor() Actor {
	return Actor{Type: m.ActorType, ID: m.ActorID, Verified: m.ActorVerified, Permission: m.Permission, RequestID: m.RequestID}
}

// newTreeEventMetadata encodes actor and reason as event metadata. It refuses a
// missing actor field, a malformed ID, and text it cannot store unchanged.
func newTreeEventMetadata(actor Actor, reason string) (json.RawMessage, error) {
	data, err := encodeMetadata(actor, reason)
	return data, refusedAs(RefusalInvalidRequest, err)
}

// encodeMetadata encodes actor and reason as event metadata.
func encodeMetadata(actor Actor, reason string) (json.RawMessage, error) {
	if err := checkActorText("actor_type", actor.Type); err != nil {
		return nil, err
	}
	actorID, err := parseActorUUID("actor_id", actor.ID)
	if err != nil {
		return nil, err
	}
	if err := checkActorText("permission", actor.Permission); err != nil {
		return nil, err
	}
	reqID, err := parseActorUUID("request_id", actor.RequestID)
	if err != nil {
		return nil, err
	}
	reason, err = trimmedReason(reason)
	if err != nil {
		return nil, err
	}
	for _, f := range []struct{ name, value string }{
		{"actor_type", actor.Type}, {"permission", actor.Permission},
	} {
		// json.Marshal replaces invalid UTF-8 and reports no error.
		if problem := platform.TextProblem(f.value); problem != "" {
			return nil, fmt.Errorf("the request's %s %q %s", f.name, f.value, problem)
		}
	}
	data, err := json.Marshal(treeEventMetadata{ActorType: actor.Type, ActorID: actorID, ActorVerified: actor.Verified,
		Permission: actor.Permission, RequestID: reqID, Reason: reason})
	if err != nil {
		return nil, fmt.Errorf("marshal event metadata: %w", err)
	}
	return data, nil
}

// checkActorText refuses an absent, blank or padded actor field.
func checkActorText(field, value string) error {
	switch trimmed := strings.TrimSpace(value); {
	case value == "":
		return fmt.Errorf("the request has no %s", field)
	case trimmed == "":
		return fmt.Errorf("the request's %s %q is blank", field, value)
	case trimmed != value:
		return fmt.Errorf("the request's %s %q starts or ends with whitespace", field, value)
	}
	return nil
}

// parseActorUUID returns value in canonical UUID form, and refuses the nil UUID.
func parseActorUUID(field, value string) (string, error) {
	id, err := parseRequestID(field, value)
	if err != nil {
		return "", err
	}
	if id == uuid.Nil {
		return "", fmt.Errorf("%s is the nil UUID", field)
	}
	return id.String(), nil
}

// trimmedReason returns reason without the whitespace around it, and refuses
// text that cannot be stored unchanged.
func trimmedReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if problem := platform.TextProblem(reason); problem != "" {
		return "", fmt.Errorf("the request's reason %q %s; nothing was appended", reason, problem)
	}
	return reason, nil
}

// requiredReason returns reason trimmed, and refuses a blank one for action.
func requiredReason(action, reason string) (string, error) {
	trimmed, err := trimmedReason(reason)
	if err != nil {
		return "", refusedAs(RefusalInvalidRequest, fmt.Errorf("%s: %w", action, err))
	}
	if trimmed == "" {
		return "", refusedAs(RefusalInvalidRequest,
			fmt.Errorf("%s: the reason is empty after trimming whitespace; nothing was appended", action))
	}
	return trimmed, nil
}

// enrollmentTime returns named, or now when named is zero. It refuses a named
// time with a blank reason.
func enrollmentTime(action string, now, named time.Time, reason string) (time.Time, error) {
	if named.IsZero() {
		return now.UTC(), nil
	}
	if strings.TrimSpace(reason) == "" {
		return time.Time{}, refusedAs(RefusalInvalidRequest,
			fmt.Errorf("%s: the request names enrollment time %s, and the reason is empty after trimming whitespace; nothing was appended",
				action, named.Format(time.RFC3339Nano)))
	}
	return named, nil
}

// enrollmentDateCode returns the code for a requested enrollment date that JSON
// cannot hold, or "" when named is zero or JSON can hold it.
func enrollmentDateCode(named time.Time) RefusalCode {
	if named.IsZero() {
		return ""
	}
	if _, err := named.MarshalJSON(); err != nil {
		return RefusalInvalidRequest
	}
	return ""
}
