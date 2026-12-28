package networkengine

import (
	"errors"
	"maps"
	"regexp"
)

// RefusalCode names why a request was refused.
type RefusalCode string

// Refusal codes.
const (
	RefusalAlreadyThere          RefusalCode = "already_there"
	RefusalDownlineDoesNotFit    RefusalCode = "downline_does_not_fit"
	RefusalHasPeopleBelow        RefusalCode = "has_people_below"
	RefusalInvalidPosition       RefusalCode = "invalid_position"
	RefusalInvalidRequest        RefusalCode = "invalid_request"
	RefusalNoSurvivingSponsor    RefusalCode = "no_surviving_sponsor"
	RefusalPersonAlreadyInTree   RefusalCode = "person_already_in_tree"
	RefusalPersonInTank          RefusalCode = "person_in_tank"
	RefusalPersonJustRemoved     RefusalCode = "person_just_removed"
	RefusalPersonNotInTank       RefusalCode = "person_not_in_tank"
	RefusalPersonNotInTree       RefusalCode = "person_not_in_tree"
	RefusalPositionNotAllowed    RefusalCode = "position_not_allowed"
	RefusalPositionRequired      RefusalCode = "position_required"
	RefusalPositionTaken         RefusalCode = "position_taken"
	RefusalRequestIDReused       RefusalCode = "request_id_reused"
	RefusalRequestRejected       RefusalCode = "request_rejected"
	RefusalRootAlreadyExists     RefusalCode = "root_already_exists"
	RefusalRootCannotLeave       RefusalCode = "root_cannot_leave"
	RefusalRootCannotMove        RefusalCode = "root_cannot_move"
	RefusalRootCannotTakeSponsor RefusalCode = "root_cannot_take_sponsor"
	RefusalSponsorInTank         RefusalCode = "sponsor_in_tank"
	RefusalSponsorIsSelf         RefusalCode = "sponsor_is_self"
	RefusalSponsorLoop           RefusalCode = "sponsor_loop"
	RefusalSponsorNotInTree      RefusalCode = "sponsor_not_in_tree"
	RefusalStructureIDInUse      RefusalCode = "structure_id_in_use"
	RefusalTargetIsBelowPerson   RefusalCode = "target_is_below_person"
	RefusalTreeNotFound          RefusalCode = "tree_not_found"
	RefusalWrongTreeType         RefusalCode = "wrong_tree_type"
)

// RefusedError is a refused request. Its text is Err's text.
type RefusedError struct {
	Code RefusalCode
	Err  error
}

func (e *RefusedError) Error() string { return e.Err.Error() }

func (e *RefusedError) Unwrap() error { return e.Err }

// policyRefusalCodes gives policy codes their refusal codes.
var policyRefusalCodes = map[string]RefusalCode{
	policyCodeCannotRemoveRoot:          RefusalRootCannotLeave,
	policyCodeRemovalDownlineDoesNotFit: RefusalDownlineDoesNotFit,
	policyCodeNoSurvivingSponsor:        RefusalNoSurvivingSponsor,
	policyCodeSponsorNotInTree:          RefusalSponsorNotInTree,
	policyCodeUserInHoldingTank:         RefusalPersonInTank,
	policyCodeUserNotInHoldingTank:      RefusalPersonNotInTank,
	policyCodeSponsorInHoldingTank:      RefusalSponsorInTank,
}

// stepRuleCodes gives step rules their refusal codes.
var stepRuleCodes = map[string]RefusalCode{
	"USER_ALREADY_EXISTS":            RefusalPersonAlreadyInTree,
	"ROOT_ALREADY_EXISTS":            RefusalRootAlreadyExists,
	engineCodeUserNotFound:           RefusalPersonNotInTree,
	"SPONSOR_NOT_FOUND":              RefusalSponsorNotInTree,
	"NIL_USER_ID":                    RefusalInvalidRequest,
	"HAS_CHILDREN":                   RefusalHasPeopleBelow,
	"POSITION_OCCUPIED":              RefusalPositionTaken,
	"INVALID_POSITION":               RefusalInvalidPosition,
	"POSITION_REQUIRED":              RefusalPositionRequired,
	"POSITION_NOT_ALLOWED":           RefusalPositionNotAllowed,
	"ROOT_CANNOT_MOVE":               RefusalRootCannotMove,
	"ROOT_CANNOT_DETACH":             RefusalRootCannotLeave,
	"ROOT_CANNOT_TAKE_SPONSOR":       RefusalRootCannotTakeSponsor,
	"SPONSOR_IS_SELF":                RefusalSponsorIsSelf,
	"SPONSOR_CYCLE_WOULD_FORM":       RefusalSponsorLoop,
	"TARGET_INSIDE_OWN_SUBTREE":      RefusalTargetIsBelowPerson,
	"DETACHED_USER_CANNOT_BE_PLACED": RefusalPersonJustRemoved,
}

var stepRefusedMessage = regexp.MustCompile(`^step \d+ \([a-z_]+\) refused: ([A-Z_]+): `)

// stepRule returns the rule a CHANGE_STEP_REFUSED message names, or "" when the
// message does not parse.
func stepRule(message string) string {
	if m := stepRefusedMessage.FindStringSubmatch(message); m != nil {
		return m[1]
	}
	return ""
}

// refusedAs returns err with code, or err unchanged when either is absent.
func refusedAs(code RefusalCode, err error) error {
	if err == nil || code == "" {
		return err
	}
	return &RefusedError{Code: code, Err: err}
}

// isRefusal reports whether err carries a refusal code.
func isRefusal(err error) bool {
	var refused *RefusedError
	return errors.As(err, &refused)
}

// codePolicyRefusal returns err with the code of the policy refusal it carries.
// It returns err unchanged when it finds no code, or when err already has one.
func codePolicyRefusal(err error) error {
	var coded *RefusedError
	var policy *PolicyRefusal
	if errors.As(err, &coded) || !errors.As(err, &policy) {
		return err
	}
	return refusedAs(policyRefusalCodes[policy.Code], err)
}

// codeStepRefusal returns err with the code its refused step has in codes. It
// returns err unchanged when there is none.
func codeStepRefusal(err error, codes map[string]RefusalCode) error {
	return refusedAs(codes[brokenStepRule(err)], err)
}

// brokenStepRule returns the rule err's refused step broke, or "" when it finds none.
func brokenStepRule(err error) string {
	var engine *EngineError
	if !errors.As(err, &engine) || engine.Code != engineCodeChangeStepRefused {
		return ""
	}
	return stepRule(engine.Message)
}

// stepCodesWithout returns stepRuleCodes without rule.
func stepCodesWithout(rule string) map[string]RefusalCode {
	codes := maps.Clone(stepRuleCodes)
	delete(codes, rule)
	return codes
}

// stepCodesFor returns the entries of stepRuleCodes for rules.
func stepCodesFor(rules ...string) map[string]RefusalCode {
	return codesFor(stepRuleCodes, rules...)
}

// codesFor returns the entries of from for rules.
func codesFor(from map[string]RefusalCode, rules ...string) map[string]RefusalCode {
	codes := make(map[string]RefusalCode, len(rules))
	for _, rule := range rules {
		codes[rule] = from[rule]
	}
	return codes
}

// absentAs returns err with code when the engine answered that it holds no such
// user, and err unchanged otherwise.
func absentAs(code RefusalCode, err error) error {
	if isEngineCode(err, engineCodeUserNotFound) {
		return refusedAs(code, err)
	}
	return err
}

// positionCode returns the code for refusing position on treeType, or "" when
// no code applies.
func positionCode(treeType string, position *int) RefusalCode {
	top, slotted := topSlots[treeType]
	switch {
	case treeType == treeTypeUnilevel && position != nil:
		return RefusalPositionNotAllowed
	case slotted && position == nil:
		return RefusalPositionRequired
	case slotted && (*position < 0 || *position > top):
		return RefusalInvalidPosition
	}
	return ""
}
