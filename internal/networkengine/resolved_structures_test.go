package networkengine

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	firstPlanID  config.PlanStructureID = "5a000000-0000-4000-8000-000000000001"
	secondPlanID config.PlanStructureID = "5a000000-0000-4000-8000-000000000002"
	savedTree                           = "7e000000-0000-4000-8000-000000000001"
)

// resolvedAs is a set that serves the plan structure firstPlanID with savedTree.
func resolvedAs(t *testing.T, kind SavedKind) ResolvedStructures {
	t.Helper()
	set, err := NewResolvedStructures(ResolvedStructure{
		PlanID: firstPlanID, Name: "Test", SavedID: uuid.MustParse(savedTree), SavedKind: kind,
	})
	require.NoError(t, err)
	return set
}

func TestResolvedStructures_GetReturnsTheEntryForAnID(t *testing.T) {
	saved := uuid.MustParse(savedTree)
	unilevel := ResolvedStructure{PlanID: firstPlanID, Name: "Unilevel", SavedID: saved, SavedKind: SavedUnilevelTree}
	stairstep := ResolvedStructure{PlanID: secondPlanID, Name: "Stairstep", SavedID: saved, SavedKind: SavedUnilevelTree}

	set, err := NewResolvedStructures(unilevel, stairstep)

	require.NoError(t, err, "two plan structures may share a saved structure")
	got, ok := set.Get(secondPlanID)
	assert.True(t, ok)
	assert.Equal(t, stairstep, got)
	got, ok = set.Get(firstPlanID)
	assert.True(t, ok)
	assert.Equal(t, unilevel, got)
	_, ok = set.Get("5a000000-0000-4000-8000-000000000003")
	assert.False(t, ok)
	_, ok = ResolvedStructures{}.Get(firstPlanID)
	assert.False(t, ok, "the zero set is empty")
}

func TestResolvedStructures_KeepsItsEntriesWhenTheCallersSliceChanges(t *testing.T) {
	entries := []ResolvedStructure{
		{PlanID: firstPlanID, Name: "Test", SavedID: uuid.MustParse(savedTree), SavedKind: SavedUnilevelTree},
	}
	set, err := NewResolvedStructures(entries...)
	require.NoError(t, err)

	entries[0].SavedID = uuid.New()

	got, _ := set.Get(firstPlanID)
	assert.Equal(t, savedTree, got.SavedID.String())
}

func TestNewResolvedStructures_AcceptsEveryKind(t *testing.T) {
	for _, kind := range []SavedKind{SavedUnilevelTree, SavedBinaryTree, SavedMatrixTree, SavedStreamline, SavedBoard} {
		got, ok := resolvedAs(t, kind).Get(firstPlanID)
		assert.True(t, ok)
		assert.Equal(t, kind, got.SavedKind)
	}
}

func TestNewResolvedStructures_RefusesABadEntry(t *testing.T) {
	good := ResolvedStructure{PlanID: firstPlanID, Name: "First", SavedID: uuid.MustParse(savedTree), SavedKind: SavedUnilevelTree}
	for _, tc := range []struct {
		name    string
		entries []ResolvedStructure
		want    string
	}{
		{"an all-zero saved ID", []ResolvedStructure{{PlanID: firstPlanID, Name: "First", SavedKind: SavedUnilevelTree}},
			`resolved structure "First" ("` + string(firstPlanID) + `"): the saved structure ID is all zeros`},
		{"no kind", []ResolvedStructure{{PlanID: firstPlanID, Name: "First", SavedID: good.SavedID}},
			`resolved structure "First" ("` + string(firstPlanID) + `"): unknown saved kind ""`},
		{"an unknown kind", []ResolvedStructure{{PlanID: firstPlanID, Name: "First", SavedID: good.SavedID, SavedKind: "bogus"}},
			`resolved structure "First" ("` + string(firstPlanID) + `"): unknown saved kind "bogus"`},
		{"a repeated plan structure ID", []ResolvedStructure{good, {PlanID: firstPlanID, Name: "Second", SavedID: uuid.New(), SavedKind: SavedBoard}},
			`resolved structures "First" and "Second" have the same plan structure ID, "` + string(firstPlanID) + `"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, err := NewResolvedStructures(tc.entries...)

			require.EqualError(t, err, tc.want)
			assert.Empty(t, set)
		})
	}
}

// calculations calls each calculation with an empty request.
var calculations = map[string]func(*EngineClient, ResolvedStructures, config.PlanStructureID) error{
	"calculate_unilevel": func(c *EngineClient, s ResolvedStructures, id config.PlanStructureID) error {
		_, err := c.CalculateUnilevel(context.Background(), s, id, CalculateUnilevelRequest{})
		return err
	},
	"calculate_generation": func(c *EngineClient, s ResolvedStructures, id config.PlanStructureID) error {
		_, err := c.CalculateGeneration(context.Background(), s, id, CalculateGenerationRequest{})
		return err
	},
	"calculate_matrix": func(c *EngineClient, s ResolvedStructures, id config.PlanStructureID) error {
		_, err := c.CalculateMatrix(context.Background(), s, id, CalculateMatrixRequest{}, breadthFirstShape, breadthFirstPlan)
		return err
	},
	"calculate_stairstep": func(c *EngineClient, s ResolvedStructures, id config.PlanStructureID) error {
		_, err := c.CalculateStairstep(context.Background(), s, id, CalculateStairstepRequest{})
		return err
	},
	"calculate_binary_pairing": func(c *EngineClient, s ResolvedStructures, id config.PlanStructureID) error {
		_, err := c.CalculateBinaryPairing(context.Background(), s, id, CalculateBinaryPairingRequest{})
		return err
	},
	"calculate_streamline": func(c *EngineClient, s ResolvedStructures, id config.PlanStructureID) error {
		_, err := c.CalculateStreamline(context.Background(), s, id, CalculateStreamlineRequest{})
		return err
	},
	"board_calculate_commissions": func(c *EngineClient, s ResolvedStructures, id config.PlanStructureID) error {
		_, err := c.CalculateBoardCommissions(context.Background(), s, id, CalculateBoardCommissionsRequest{})
		return err
	},
}

func TestCalculations_RefuseAPlanStructureTheSetDoesNotHold(t *testing.T) {
	for op, calculate := range calculations {
		t.Run(op, func(t *testing.T) {
			mock := &mockTransport{}

			err := calculate(newEngineClientWithTransport(mock), resolvedAs(t, SavedUnilevelTree), secondPlanID)

			require.EqualError(t, err, op+`: no resolved structure has the plan structure ID "`+string(secondPlanID)+`"`)
			assert.Empty(t, mock.lastOp, "the op sent")
		})
	}
}

func TestCalculateUnilevel_ReturnsTheWorkersRefusalOfAPlanStructureID(t *testing.T) {
	client, err := NewEngineClient(context.Background(), findWorkerBinary(t))
	require.NoError(t, err)
	defer func() { _ = client.Stop() }()
	require.NoError(t, client.LoadPlan(context.Background(), json.RawMessage(testPlanJSON)))
	require.NoError(t, client.CreateTree(context.Background(), savedTree, "unilevel"))

	for name, tc := range map[string]struct {
		id            config.PlanStructureID
		code, message string
	}{
		"text that is not a UUID": {"Test", "INVALID_PARAMS",
			`"Test" is not a plan structure id; it takes a lowercase hyphenated UUID that is not all zeros`},
		"an upper case UUID": {"5A000000-0000-4000-8000-000000000001", "INVALID_PARAMS",
			`"5A000000-0000-4000-8000-000000000001" is not a plan structure id`},
		"an ID the plan does not have": {secondPlanID, "PLAN_STRUCTURE_NOT_FOUND",
			"the loaded plan has no structure with id " + string(secondPlanID)},
	} {
		t.Run(name, func(t *testing.T) {
			set, err := NewResolvedStructures(ResolvedStructure{
				PlanID: tc.id, Name: "Test", SavedID: uuid.MustParse(savedTree), SavedKind: SavedUnilevelTree,
			})
			require.NoError(t, err)

			_, err = client.CalculateUnilevel(context.Background(), set, tc.id, CalculateUnilevelRequest{})

			var refusal *EngineError
			require.ErrorAs(t, err, &refusal)
			assert.Equal(t, tc.code, refusal.Code)
			assert.Contains(t, refusal.Message, tc.message)
		})
	}
}

// sentStructures is the structures map of a resolvedAs set, as evaluate_ranks sends it.
const sentStructures = `"structures":{"` + string(firstPlanID) + `":"` + savedTree + `"}`

func TestEvaluateRanks_SendsAnEmptySetAsAnEmptyMap(t *testing.T) {
	mock := &mockTransport{response: json.RawMessage(`{"ranks":{}}`)}

	_, err := newEngineClientWithTransport(mock).EvaluateRanks(context.Background(), ResolvedStructures{}, EvaluateRanksRequest{})

	require.NoError(t, err)
	assert.Contains(t, string(mock.lastParams), `"structures":{}`)
}

func TestEvaluateRanks_SendsEachPlanStructuresOwnSavedID(t *testing.T) {
	const otherTree = "7e000000-0000-4000-8000-000000000002"
	set, err := NewResolvedStructures(
		ResolvedStructure{PlanID: firstPlanID, Name: "Test", SavedID: uuid.MustParse(savedTree), SavedKind: SavedUnilevelTree},
		ResolvedStructure{PlanID: secondPlanID, Name: "Other", SavedID: uuid.MustParse(otherTree), SavedKind: SavedUnilevelTree},
	)
	require.NoError(t, err)
	mock := &mockTransport{response: json.RawMessage(`{"ranks":{}}`)}

	_, err = newEngineClientWithTransport(mock).EvaluateRanks(context.Background(), set, EvaluateRanksRequest{})

	require.NoError(t, err)
	var sent struct {
		Structures map[string]string `json:"structures"`
	}
	require.NoError(t, json.Unmarshal(mock.lastParams, &sent))
	assert.Equal(t, map[string]string{string(firstPlanID): savedTree, string(secondPlanID): otherTree}, sent.Structures)
}

func TestEvaluateRanks_ReturnsTheWorkersRefusalOfAPlanStructureID(t *testing.T) {
	client, err := NewEngineClient(context.Background(), findWorkerBinary(t))
	require.NoError(t, err)
	defer func() { _ = client.Stop() }()
	require.NoError(t, client.LoadPlan(context.Background(), json.RawMessage(rankIntegrationPlanJSON)))

	for id, want := range map[config.PlanStructureID]EngineError{
		"Test": {Code: "INVALID_PARAMS",
			Message: `"Test" is not a plan structure id; it takes a lowercase hyphenated UUID that is not all zeros`},
		secondPlanID: {Code: "PLAN_STRUCTURE_NOT_FOUND",
			Message: "`structures` has plan structure " + string(secondPlanID) + ", and the loaded plan does not"},
	} {
		t.Run(string(id), func(t *testing.T) {
			set, err := NewResolvedStructures(ResolvedStructure{
				PlanID: id, Name: "Test", SavedID: uuid.MustParse(savedTree), SavedKind: SavedUnilevelTree,
			})
			require.NoError(t, err)

			_, err = client.EvaluateRanks(context.Background(), set, EvaluateRanksRequest{})

			var refusal *EngineError
			require.ErrorAs(t, err, &refusal)
			assert.Equal(t, want.Code, refusal.Code)
			assert.Contains(t, refusal.Message, want.Message)
		})
	}
}
