package networkengine

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStructureLinks_PayAndRankRequestsNameTheLinkedTree(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := pgContainer.NewPool(t)
	events, links := platform.NewPostgresEventStore(pool), NewPostgresStructureLinkStore(pool)
	appendDirect(t, events, EventTypeRootAdded, RootAddedPayload{TreeID: writerTree, UserID: writerRoot, SponsorID: writerRoot,
		EnrolledAt: writeTime, TreeType: treeTypeUnilevel})
	linker, resolver := NewStructureLinker(links, events), NewStructureResolver(links)
	plan := monthlyWindowPlan("2026-01-01", 6)
	plan.Structures = []config.StructureConfig{{ID: firstPlanID, Name: "Team", Type: "unilevel"}}

	before, err := resolver.Resolve(ctx, plan)
	require.NoError(t, err)
	_, err = before.ForRun()
	var unresolved *UnresolvedStructuresError
	require.ErrorAs(t, err, &unresolved, "a run before the link")
	_, err = linker.Link(ctx, LinkRequest{PlanID: firstPlanID, PlanType: "unilevel", SavedID: uuid.MustParse(writerTree), Actor: testActor, Reason: "launch"})
	require.NoError(t, err)
	resolved, err := resolver.Resolve(ctx, plan)
	require.NoError(t, err)
	set, err := resolved.ForRun()
	require.NoError(t, err)

	pay := &mockTransport{response: json.RawMessage(`{"earnings":[],"walks":[],"plan":{"name":"Test","version":2,"hash":"sha256:00"}}`)}
	_, err = newEngineClientWithTransport(pay).CalculateUnilevel(ctx, set.Resolved(), firstPlanID, CalculateUnilevelRequest{})
	require.NoError(t, err)
	var paid struct {
		Structure       string `json:"structure"`
		PlanStructureID string `json:"plan_structure_id"`
	}
	require.NoError(t, json.Unmarshal(pay.lastParams, &paid))
	assert.Equal(t, writerTree, paid.Structure)
	assert.Equal(t, string(firstPlanID), paid.PlanStructureID)

	rank := &mockTransport{response: json.RawMessage(`{"ranks":{}}`)}
	driver, err := NewRankDriver(newEngineClientWithTransport(rank), NewMemoryQualificationHistoryStore(), plan, NewMemoryPeriodInputProvider())
	require.NoError(t, err)
	_, err = driver.EvaluatePeriod(ctx, resolved.Linked(), dateOf(t, "2026-09-23"))
	require.NoError(t, err)
	var sent struct {
		Structures map[string]string `json:"structures"`
	}
	require.NoError(t, json.Unmarshal(rank.lastParams, &sent))
	assert.Equal(t, map[string]string{string(firstPlanID): writerTree}, sent.Structures)
}
