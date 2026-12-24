package networkengine

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStreamStepRuleCodes_CoverTheSharedRuleList(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(contractFixtureDir, "lists", "stream_step_rules.json"))
	require.NoError(t, err)
	var rules []string
	require.NoError(t, json.Unmarshal(data, &rules))
	require.NotEmpty(t, rules)

	require.ElementsMatch(t, rules, slices.Collect(maps.Keys(streamStepRuleCodes)))
}

func TestCodeStepRefusal_GivesEachStreamStepRuleItsCode(t *testing.T) {
	want := map[string]RefusalCode{
		"EMPTY_LIST":               "plan_not_accepted",
		"NIL_USER_ID":              "invalid_request",
		"REPEATED_ENTRY":           "plan_not_accepted",
		"SPONSOR_CYCLE_WOULD_FORM": "sponsor_loop",
		"SPONSOR_IS_SELF":          "sponsor_is_self",
		"SPONSOR_NOT_FOUND":        "sponsor_not_in_streamline",
		"STREAM_ALREADY_FROZEN":    "plan_not_accepted",
		"STREAM_COUNT_ZERO":        "plan_not_accepted",
		"STREAM_IDS_EXHAUSTED":     "stream_ids_exhausted",
		"STREAM_ID_NOT_NEXT":       "plan_not_accepted",
		"STREAM_NOT_EMPTY":         "plan_not_accepted",
		"STREAM_NOT_FOUND":         "stream_not_found",
		"STREAM_NOT_FROZEN":        "plan_not_accepted",
		"TOO_MANY_STREAMS_OPENED":  "allowance_above_limit",
		"USER_ALREADY_EXISTS":      "person_already_in_streamline",
		"USER_NOT_FOUND":           "person_not_in_streamline",
	}
	require.Len(t, want, len(streamStepRuleCodes))
	for rule, code := range want {
		t.Run(rule, func(t *testing.T) {
			requireCode(t, codeStepRefusal(stepRefused(rule), streamStepRuleCodes), code)
		})
	}
}

func TestStreamStepCodesFor_KeepsOnlyTheRulesNamed(t *testing.T) {
	require.Equal(t, map[string]RefusalCode{"STREAM_NOT_FOUND": "stream_not_found"}, codesFor(streamStepRuleCodes, "STREAM_NOT_FOUND"))
	require.Empty(t, codesFor(streamStepRuleCodes))
}

func TestBrokenStepRule(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(contractFixtureDir, "apply_stream_change_step_refused.json"))
	require.NoError(t, err)
	var fixture struct {
		ExpectedResponse struct {
			Error struct {
				Code            string `json:"code"`
				MessageContains string `json:"message_contains"`
			} `json:"error"`
		} `json:"expected_response"`
	}
	require.NoError(t, json.Unmarshal(data, &fixture))
	refused := fixture.ExpectedResponse.Error

	require.Equal(t, "STREAM_ID_NOT_NEXT", brokenStepRule(&EngineError{Code: refused.Code, Message: refused.MessageContains}))
	require.Equal(t, "STREAM_NOT_FOUND", brokenStepRule(stepRefused("STREAM_NOT_FOUND")))
	require.Empty(t, brokenStepRule(&EngineError{Code: "STREAM_NOT_FOUND", Message: "why"}))
	require.Empty(t, brokenStepRule(nil))
}
