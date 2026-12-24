package networkengine

// The codes a refused streamline request can carry, besides those of any request.
const (
	RefusalAllowanceAboveLimit       RefusalCode = "allowance_above_limit"
	RefusalNoStreamAvailable         RefusalCode = "no_stream_available"
	RefusalPersonAlreadyInStreamline RefusalCode = "person_already_in_streamline"
	RefusalPersonNotInStreamline     RefusalCode = "person_not_in_streamline"
	RefusalPlanNotAccepted           RefusalCode = "plan_not_accepted"
	RefusalSponsorNotInStream        RefusalCode = "sponsor_not_in_stream"
	RefusalSponsorNotInStreamline    RefusalCode = "sponsor_not_in_streamline"
	RefusalSponsorRequired           RefusalCode = "sponsor_required"
	RefusalStreamChoiceNotAllowed    RefusalCode = "stream_choice_not_allowed"
	RefusalStreamFrozenForSponsor    RefusalCode = "stream_frozen_for_sponsor"
	RefusalStreamIDsExhausted        RefusalCode = "stream_ids_exhausted"
	RefusalStreamNotFound            RefusalCode = "stream_not_found"
)

// Stream step rules that a value in a request can break.
const (
	stepRuleStreamIDsExhausted   = "STREAM_IDS_EXHAUSTED"
	stepRuleStreamNotFound       = "STREAM_NOT_FOUND"
	stepRuleTooManyStreamsOpened = "TOO_MANY_STREAMS_OPENED"
)

// streamStepRuleCodes gives stream step rules their refusal codes.
var streamStepRuleCodes = map[string]RefusalCode{
	"EMPTY_LIST":                 RefusalPlanNotAccepted,
	"NIL_USER_ID":                RefusalInvalidRequest,
	"REPEATED_ENTRY":             RefusalPlanNotAccepted,
	"SPONSOR_CYCLE_WOULD_FORM":   RefusalSponsorLoop,
	"SPONSOR_IS_SELF":            RefusalSponsorIsSelf,
	"SPONSOR_NOT_FOUND":          RefusalSponsorNotInStreamline,
	"STREAM_ALREADY_FROZEN":      RefusalPlanNotAccepted,
	"STREAM_COUNT_ZERO":          RefusalPlanNotAccepted,
	stepRuleStreamIDsExhausted:   RefusalStreamIDsExhausted,
	"STREAM_ID_NOT_NEXT":         RefusalPlanNotAccepted,
	"STREAM_NOT_EMPTY":           RefusalPlanNotAccepted,
	stepRuleStreamNotFound:       RefusalStreamNotFound,
	"STREAM_NOT_FROZEN":          RefusalPlanNotAccepted,
	stepRuleTooManyStreamsOpened: RefusalAllowanceAboveLimit,
	"USER_ALREADY_EXISTS":        RefusalPersonAlreadyInStreamline,
	engineCodeUserNotFound:       RefusalPersonNotInStreamline,
}

// streamStepCodesFor returns the entries of streamStepRuleCodes for rules.
func streamStepCodesFor(rules ...string) map[string]RefusalCode {
	codes := make(map[string]RefusalCode, len(rules))
	for _, rule := range rules {
		codes[rule] = streamStepRuleCodes[rule]
	}
	return codes
}
