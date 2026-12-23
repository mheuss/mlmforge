package networkengine

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requireCode requires err to carry code, or to carry no code when code is "".
func requireCode(t *testing.T, err error, code RefusalCode) {
	t.Helper()
	require.Error(t, err)
	var refused *RefusedError
	if !errors.As(err, &refused) {
		require.Equal(t, code, RefusalCode(""), "err carries no code: %v", err)
		return
	}
	require.Equal(t, code, refused.Code, "%v", err)
}

// stepRefused returns an engine error for a placement step that broke rule.
func stepRefused(rule string) *EngineError {
	return &EngineError{Code: engineCodeChangeStepRefused, Message: "step 0 (place) refused: " + rule + ": why"}
}

func TestStepRuleCodes_CoverTheSharedRuleList(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(contractFixtureDir, "lists", "change_step_rules.json"))
	require.NoError(t, err)
	var rules []string
	require.NoError(t, json.Unmarshal(data, &rules))
	require.NotEmpty(t, rules)

	assert.ElementsMatch(t, rules, slices.Collect(maps.Keys(stepRuleCodes)))
	for _, rule := range rules {
		assert.NotEmpty(t, stepRuleCodes[rule], "rule %s has no code", rule)
	}
}

func TestCodeStepRefusal_GivesEachStepRuleItsCode(t *testing.T) {
	for rule, code := range map[string]RefusalCode{
		"USER_ALREADY_EXISTS":            "person_already_in_tree",
		"ROOT_ALREADY_EXISTS":            "root_already_exists",
		"USER_NOT_FOUND":                 "person_not_in_tree",
		"SPONSOR_NOT_FOUND":              "sponsor_not_in_tree",
		"NIL_USER_ID":                    "invalid_request",
		"HAS_CHILDREN":                   "has_people_below",
		"POSITION_OCCUPIED":              "position_taken",
		"INVALID_POSITION":               "invalid_position",
		"POSITION_REQUIRED":              "position_required",
		"POSITION_NOT_ALLOWED":           "position_not_allowed",
		"ROOT_CANNOT_MOVE":               "root_cannot_move",
		"ROOT_CANNOT_DETACH":             "root_cannot_leave",
		"ROOT_CANNOT_TAKE_SPONSOR":       "root_cannot_take_sponsor",
		"SPONSOR_IS_SELF":                "sponsor_is_self",
		"SPONSOR_CYCLE_WOULD_FORM":       "sponsor_loop",
		"TARGET_INSIDE_OWN_SUBTREE":      "target_is_below_person",
		"DETACHED_USER_CANNOT_BE_PLACED": "person_just_removed",
	} {
		t.Run(rule, func(t *testing.T) {
			engineErr := stepRefused(rule)
			plain := fmt.Errorf("check_change returned: %w", engineErr)

			err := codeStepRefusal(plain, stepRuleCodes)

			requireCode(t, err, code)
			assert.EqualError(t, err, plain.Error())
			assert.ErrorIs(t, err, engineErr)
			assert.Same(t, plain, codeStepRefusal(plain, nil), "with no codes")
		})
	}
}

func TestCodePolicyRefusal_GivesEachPolicyCodeItsCode(t *testing.T) {
	for policy, code := range map[string]RefusalCode{
		"CANNOT_REMOVE_ROOT":            "root_cannot_leave",
		"REMOVAL_DOWNLINE_DOES_NOT_FIT": "downline_does_not_fit",
		"NO_SURVIVING_SPONSOR":          "no_surviving_sponsor",
		"SPONSOR_NOT_IN_TREE":           "sponsor_not_in_tree",
		"USER_IN_HOLDING_TANK":          "person_in_tank",
		"USER_NOT_IN_HOLDING_TANK":      "person_not_in_tank",
		"POSITION_REQUIRED":             "",
		"SPONSOR_IN_HOLDING_TANK":       "sponsor_in_tank",
		"SPONSORLESS_WITH_RECRUITS":     "",
		"A_CODE_NO_POLICY_HAS":          "",
	} {
		t.Run(policy, func(t *testing.T) {
			refusal := &PolicyRefusal{Code: policy, Message: "why"}
			plain := fmt.Errorf("plan: %w", refusal)

			err := codePolicyRefusal(plain)

			requireCode(t, err, code)
			assert.EqualError(t, err, plain.Error())
			assert.ErrorIs(t, err, refusal)
		})
	}
}

func TestCodeRefusals_LeaveAnyOtherErrorAsItWas(t *testing.T) {
	stepMessage := func(message string) error {
		return &EngineError{Code: engineCodeChangeStepRefused, Message: message}
	}
	for name, plain := range map[string]error{
		"a rule nobody listed":              stepRefused("A_RULE_NOBODY_LISTED"),
		"a message with no step":            stepMessage("refused: USER_NOT_FOUND: why"),
		"a message with no rule":            stepMessage("step 0 (place) refused: user not found"),
		"a rule later in the message":       stepMessage("step 0 (place) refused: why: USER_NOT_FOUND: why"),
		"an empty message":                  stepMessage(""),
		"a bare rule code":                  &EngineError{Code: "USER_NOT_FOUND", Message: "user x not found in tree"},
		"a final-state refusal":             &EngineError{Code: "CHANGE_FINAL_STATE_REFUSED", Message: "the final state fails the slot check for users [x]"},
		"a user left with no sponsor":       &EngineError{Code: "SPONSORLESS_NON_ROOT", Message: "user x is left with no live sponsor after step 0"},
		"an unusable tree":                  &EngineError{Code: "TREE_UNUSABLE", Message: "structure 'x' is unusable"},
		"a tree the engine already holds":   &EngineError{Code: engineCodeTreeExists, Message: "structure 'x' already exists"},
		"an error that is no engine answer": errors.New("connection reset by peer"),
	} {
		t.Run(name, func(t *testing.T) {
			require.Same(t, plain, codeStepRefusal(plain, stepRuleCodes))
			require.Same(t, plain, codePolicyRefusal(plain))
		})
	}
}

func TestCodePolicyRefusal_KeepsACodeTheErrorAlreadyHas(t *testing.T) {
	coded := fmt.Errorf("plan: %w", refusedAs(RefusalAlreadyThere, &PolicyRefusal{Code: policyCodeUserInHoldingTank}))

	require.Same(t, coded, codePolicyRefusal(coded))
}

func TestStepRule_ReadsTheSharedFixturesMessage(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(contractFixtureDir, "apply_change_step_refused.json"))
	require.NoError(t, err)
	var fixture struct {
		ExpectedResponse struct {
			Error struct {
				MessageContains string `json:"message_contains"`
			} `json:"error"`
		} `json:"expected_response"`
	}
	require.NoError(t, json.Unmarshal(data, &fixture))

	assert.Equal(t, "USER_NOT_FOUND", stepRule(fixture.ExpectedResponse.Error.MessageContains))
}

func TestStepRule_ReadsEachStepKindAtAnyIndex(t *testing.T) {
	for i, kind := range []string{StepPlaceRoot, StepPlace, StepMove, StepDetachLeaf, StepDetachNode, StepDetachSubtree, StepSetSponsor} {
		t.Run(kind, func(t *testing.T) {
			for _, index := range []int{i, i + 10, i + 100} {
				message := fmt.Sprintf("step %d (%s) refused: USER_NOT_FOUND: why", index, kind)
				assert.Equal(t, "USER_NOT_FOUND", stepRule(message), message)
			}
		})
	}
}

func TestPositionCode(t *testing.T) {
	for _, tc := range []struct {
		treeType string
		position *int
		want     RefusalCode
	}{
		{treeTypeUnilevel, nil, ""},
		{treeTypeUnilevel, intPtr(0), "position_not_allowed"},
		{treeTypeUnilevel, intPtr(-1), "position_not_allowed"},
		{treeTypeBinary, nil, "position_required"},
		{treeTypeBinary, intPtr(-1), "invalid_position"},
		{treeTypeBinary, intPtr(0), ""},
		{treeTypeBinary, intPtr(1), ""},
		{treeTypeBinary, intPtr(2), "invalid_position"},
		{treeTypeMatrix, nil, "position_required"},
		{treeTypeMatrix, intPtr(-1), "invalid_position"},
		{treeTypeMatrix, intPtr(255), ""},
		{treeTypeMatrix, intPtr(256), "invalid_position"},
		{"streamline", intPtr(0), ""},
	} {
		position := "no position"
		if tc.position != nil {
			position = fmt.Sprintf("position %d", *tc.position)
		}
		t.Run(tc.treeType+", "+position, func(t *testing.T) {
			assert.Equal(t, tc.want, positionCode(tc.treeType, tc.position))
		})
	}
}
