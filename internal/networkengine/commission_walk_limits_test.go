package networkengine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/stretchr/testify/require"
)

// resultWithWalks builds a commission result whose walks hold the given step counts.
func resultWithWalks(stepCounts ...int) json.RawMessage {
	walks := make([]string, len(stepCounts))
	for i, count := range stepCounts {
		walks[i] = `{"steps":[` + strings.TrimSuffix(strings.Repeat("{},", count), ",") + `]}`
	}
	return json.RawMessage(`{"earnings":[],"walks":[` + strings.Join(walks, ",") + `],"plan":{"name":"Test"}}`)
}

func TestMaxWalkLimits_MatchTheSharedFixture(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(contractFixtureDir, "lists", "commission_walk_limits.json"))
	require.NoError(t, err)
	var limits map[string]int
	require.NoError(t, json.Unmarshal(data, &limits))

	require.Equal(t, map[string]int{
		"max_walk_records_per_response": maxWalkRecords,
		"max_walk_steps_per_response":   maxWalkSteps,
	}, limits)
}

func TestCheckWalkLimits_CountsTheWholeResult(t *testing.T) {
	require.NoError(t, checkWalkLimits(resultWithWalks(2, 3), 5, 2))
	require.EqualError(t, checkWalkLimits(resultWithWalks(2, 4), 5, 2),
		"walk steps reached 6; the limit is 5")
	require.EqualError(t, checkWalkLimits(resultWithWalks(0, 0, 0), 5, 2),
		"walk records reached 3; the limit is 2")
}

func TestCommissionCalculationResultDTO_HoldsWalksToTheLimits(t *testing.T) {
	decode := func(data json.RawMessage) (CommissionCalculationResultDTO, error) {
		var got CommissionCalculationResultDTO
		err := json.Unmarshal(data, &got)
		return got, err
	}

	got, err := decode(resultWithWalks(250_000, 350_000))
	require.NoError(t, err)
	require.Len(t, got.Walks, 2)
	require.Len(t, got.Walks[1].Steps, 350_000)

	got, err = decode(resultWithWalks(250_000, 350_001))
	require.EqualError(t, err, "walk steps reached 600001; the limit is 600000")
	require.Zero(t, got)

	got, err = decode(resultWithWalks(make([]int, 300_000)...))
	require.NoError(t, err)
	require.Len(t, got.Walks, 300_000)

	got, err = decode(resultWithWalks(make([]int, 300_001)...))
	require.EqualError(t, err, "walk records reached 300001; the limit is 300000")
	require.Zero(t, got)
}

func TestCommissionCalculationResultDTO_DecodesLikeTheBareStruct(t *testing.T) {
	type bare CommissionCalculationResultDTO
	cases := map[string]struct {
		data    string
		refused bool
	}{
		"null":                {`null`, false},
		"null walks":          {`{"walks":null}`, false},
		"null steps":          {`{"walks":[{"steps":null}]}`, false},
		"unknown key":         {`{"extra":1,"walks":[{"extra":1,"steps":[{"extra":1}]}]}`, false},
		"key in another case": {`{"WALKS":[{"Steps":[{"Consumed":true}]}]}`, false},
		"repeated key":        {`{"walks":[{"steps":[{},{}]}],"walks":[{"steps":[{}]}]}`, false},
		"wrong step type":     {`{"walks":[{"steps":[{"consumed":"yes"}]}]}`, true},
		"walks not a list":    {`{"walks":{}}`, true},
		"steps not a list":    {`{"walks":[{"steps":3}]}`, true},
		"level over uint8":    {`{"earnings":[{"level":256}]}`, true},
		"cut short":           {`{"walks":[`, true},
		"text after the end":  {`{"walks":[]} x`, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var want bare
			require.Equal(t, tc.refused, json.Unmarshal([]byte(tc.data), &want) != nil)

			var got CommissionCalculationResultDTO
			require.Equal(t, tc.refused, json.Unmarshal([]byte(tc.data), &got) != nil)
			if !tc.refused {
				require.Equal(t, CommissionCalculationResultDTO(want), got)
			}
		})
	}
}

func TestEngineClient_EveryWalkCalculatorRefusesAResultOverALimit(t *testing.T) {
	ctx := context.Background()
	calls := map[string]func(*EngineClient) (CommissionCalculationResultDTO, error){
		"calculate_unilevel": func(c *EngineClient) (CommissionCalculationResultDTO, error) {
			return c.CalculateUnilevel(ctx, resolvedAs(t, SavedUnilevelTree), firstPlanID, CalculateUnilevelRequest{})
		},
		"calculate_generation": func(c *EngineClient) (CommissionCalculationResultDTO, error) {
			return c.CalculateGeneration(ctx, resolvedAs(t, SavedUnilevelTree), firstPlanID, CalculateGenerationRequest{})
		},
		"calculate_matrix": func(c *EngineClient) (CommissionCalculationResultDTO, error) {
			return c.CalculateMatrix(ctx, resolvedAs(t, SavedMatrixTree), firstPlanID, CalculateMatrixRequest{},
				breadthFirstShape, breadthFirstPlan)
		},
		"calculate_stairstep": func(c *EngineClient) (CommissionCalculationResultDTO, error) {
			return c.CalculateStairstep(ctx, resolvedAs(t, SavedUnilevelTree), firstPlanID, CalculateStairstepRequest{})
		},
		"calculate_streamline": func(c *EngineClient) (CommissionCalculationResultDTO, error) {
			return c.CalculateStreamline(ctx, resolvedAs(t, SavedStreamline), firstPlanID, CalculateStreamlineRequest{})
		},
	}
	tooMany := resultWithWalks(600_001)
	for op, call := range calls {
		t.Run(op, func(t *testing.T) {
			mock := &mockTransport{response: tooMany}
			got, err := call(newEngineClientWithTransport(mock))
			require.EqualError(t, err, "unmarshal "+op+": walk steps reached 600001; the limit is 600000")
			require.Equal(t, op, mock.lastOp)
			require.Zero(t, got)
		})
	}
}

func TestEngineClient_CalculateUnilevel_ReturnsTheWorkersWalkRefusal(t *testing.T) {
	ctx := context.Background()
	client, err := NewEngineClient(ctx, findWorkerBinary(t))
	require.NoError(t, err)
	defer func() { _ = client.Stop() }()

	plan := strings.Replace(testPlanJSON, `"commissionable_depth": 3`, `"commissionable_depth": 255`, 1)
	require.NotEqual(t, testPlanJSON, plan)
	require.NoError(t, client.LoadPlan(ctx, json.RawMessage(plan)))
	require.NoError(t, client.CreateTree(ctx, savedTree, "unilevel"))

	person := func(n int) string { return uuid.MustParse(fmt.Sprintf("00000000-0000-0000-0000-%012d", n+1)).String() }
	snapshots := map[string]DistributorSnapshotDTO{}
	for n := range 251 {
		if n == 0 {
			require.NoError(t, seedRoot(ctx, client, savedTree, person(n), 100))
		} else {
			require.NoError(t, seedNode(ctx, client, savedTree, person(n), person(n-1), person(n-1), int64(100+n)))
		}
		snapshots[person(n)] = DistributorSnapshotDTO{
			Rank: "member", PersonalVolume: dec.MustParse("100"), Status: "active", HasOrderInPeriod: true,
		}
	}
	buy := func(n int) VolumeSourceDTO {
		return VolumeSourceDTO{SourceID: person(n), CVAmount: dec.MustParse("1")}
	}
	// 2,400 purchases with 250 people above each, then one with a single person above.
	overSteps := append(slices.Repeat([]VolumeSourceDTO{buy(250)}, 2_400), buy(1))
	// Nobody is above the root, so each of these walks has no steps.
	overRecords := slices.Repeat([]VolumeSourceDTO{buy(0)}, 300_001)

	for _, tc := range []struct {
		name    string
		volume  []VolumeSourceDTO
		message string
	}{
		{"steps", overSteps, "walk steps reached 600001; the limit is 600000"},
		{"records", overRecords, "walk records reached 300001; the limit is 300000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := client.CalculateUnilevel(ctx, resolvedAs(t, SavedUnilevelTree), firstPlanID,
				CalculateUnilevelRequest{Snapshots: snapshots, Volume: tc.volume})
			var refusal *EngineError
			require.ErrorAs(t, err, &refusal)
			require.Equal(t, EngineError{Code: "CALCULATION_ERROR", Message: tc.message}, *refusal)
			require.Zero(t, got)
		})
	}
}
