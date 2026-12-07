package networkengine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// restoredNode is one user's place in a tree.
type restoredNode struct {
	Parent     *string
	Sponsor    *string
	Depth      uint32
	Slot       *int
	EnrolledAt int64
}

// treeState is every user an engine holds from a tree's root down, and the
// holding tank of a matrix tree.
type treeState struct {
	Nodes map[string]restoredNode
	Tank  []HoldingTankEntryDTO
}

// treeStateReader is the engine surface readTreeState reads.
type treeStateReader interface {
	TreeInspector
	GetDownline(ctx context.Context, structure, userID string, depth uint32) ([]EngineNode, error)
	GetHoldingTank(ctx context.Context, structure, sponsorID string) ([]HoldingTankEntryDTO, error)
}

// readRestoredNode reads one user's place in tree from engine.
func readRestoredNode(ctx context.Context, engine TreeInspector, tree, user, treeType string) (restoredNode, error) {
	pos, err := engine.GetPosition(ctx, tree, user)
	if err != nil {
		return restoredNode{}, fmt.Errorf("position of %s in tree %s: %w", user, tree, err)
	}
	node := restoredNode{Parent: pos.ParentUserID, Sponsor: pos.SponsorUserID, Depth: pos.Depth, EnrolledAt: pos.EnrolledAt}
	switch treeType {
	case treeTypeBinary, treeTypeMatrix:
		slot := pos.Position
		node.Slot = &slot
	case treeTypeUnilevel:
		node.Slot = nil
	default:
		return restoredNode{}, fmt.Errorf("tree %s has type %q, which readRestoredNode has no slot rule for", tree, treeType)
	}
	return node, nil
}

// readTreeState reads tree from engine, from root down.
func readTreeState(ctx context.Context, engine treeStateReader, tree, root, treeType string) (treeState, error) {
	below, err := engine.GetDownline(ctx, tree, root, 0)
	if err != nil {
		return treeState{}, fmt.Errorf("downline of %s in tree %s: %w", root, tree, err)
	}
	users := []string{root}
	for _, n := range below {
		users = append(users, n.UserID)
	}
	state := treeState{Nodes: make(map[string]restoredNode, len(users))}
	for _, user := range users {
		if _, seen := state.Nodes[user]; seen {
			return treeState{}, fmt.Errorf("tree %s lists %s twice from %s down", tree, user, root)
		}
		node, err := readRestoredNode(ctx, engine, tree, user, treeType)
		if err != nil {
			return treeState{}, err
		}
		state.Nodes[user] = node
	}
	if treeType == treeTypeMatrix {
		tank, err := engine.GetHoldingTank(ctx, tree, "")
		if err != nil {
			return treeState{}, fmt.Errorf("holding tank of tree %s: %w", tree, err)
		}
		state.Tank = tank
	}
	return state, nil
}

// diffTreeStates lists each way got differs from want, one line each, in a
// set order.
func diffTreeStates(want, got treeState) []string {
	var diffs []string
	for _, user := range slices.Sorted(maps.Keys(want.Nodes)) {
		w := want.Nodes[user]
		g, ok := got.Nodes[user]
		if !ok {
			diffs = append(diffs, fmt.Sprintf("user %s: in want, missing from got", user))
			continue
		}
		diffs = appendFieldDiff(diffs, user, "parent", optionalText(w.Parent), optionalText(g.Parent))
		diffs = appendFieldDiff(diffs, user, "sponsor", optionalText(w.Sponsor), optionalText(g.Sponsor))
		diffs = appendFieldDiff(diffs, user, "depth", fmt.Sprint(w.Depth), fmt.Sprint(g.Depth))
		diffs = appendFieldDiff(diffs, user, "slot", optionalText(w.Slot), optionalText(g.Slot))
		diffs = appendFieldDiff(diffs, user, "enrolled_at", fmt.Sprint(w.EnrolledAt), fmt.Sprint(g.EnrolledAt))
	}
	for _, user := range slices.Sorted(maps.Keys(got.Nodes)) {
		if _, ok := want.Nodes[user]; !ok {
			diffs = append(diffs, fmt.Sprintf("user %s: missing from want, in got", user))
		}
	}
	wantTank, gotTank := tankLines(want.Tank), tankLines(got.Tank)
	if !slices.Equal(wantTank, gotTank) {
		diffs = append(diffs, fmt.Sprintf("holding tank: want [%s], got [%s]",
			strings.Join(wantTank, "; "), strings.Join(gotTank, "; ")))
	}
	return diffs
}

// appendFieldDiff appends a line naming field when want and got differ.
func appendFieldDiff(diffs []string, user, field, want, got string) []string {
	if want == got {
		return diffs
	}
	return append(diffs, fmt.Sprintf("user %s: %s want %s, got %s", user, field, want, got))
}

// optionalText renders the value p points at, or "none" when p is nil.
func optionalText[T any](p *T) string {
	if p == nil {
		return "none"
	}
	return fmt.Sprint(*p)
}

// tankLines renders each holding tank entry as one line, in tank order.
func tankLines(tank []HoldingTankEntryDTO) []string {
	lines := make([]string, 0, len(tank))
	for _, e := range tank {
		lines = append(lines, fmt.Sprintf("%s sponsor %s enrolled_at %d", e.UserID, optionalText(e.SponsorUserID), e.EnrolledAt))
	}
	return lines
}

// sameTreeReporter is the testing.T surface requireSameTree needs.
type sameTreeReporter interface {
	require.TestingT
	Helper()
}

// requireSameTree fails t unless got holds the tree want holds, from root down.
func requireSameTree(t sameTreeReporter, want, got treeStateReader, tree, root, treeType string) {
	t.Helper()
	require.NotSame(t, want, got, "want and got are the same engine")
	ctx := context.Background()
	wantState, err := readTreeState(ctx, want, tree, root, treeType)
	require.NoError(t, err, "reading tree %s from the want engine", tree)
	require.Nil(t, wantState.Nodes[root].Parent, "user %s in tree %s has a parent, so it is not the root", root, tree)
	gotState, err := readTreeState(ctx, got, tree, root, treeType)
	require.NoError(t, err, "reading tree %s from the got engine", tree)
	if diffs := diffTreeStates(wantState, gotState); len(diffs) > 0 {
		require.Failf(t, "the two engines hold different trees",
			"tree %s, read from %s down:\n%s", tree, root, strings.Join(diffs, "\n"))
	}
}

// requireNode fails t unless engine holds user in tree at want.
func requireNode(t *testing.T, engine TreeInspector, tree, user, treeType string, want restoredNode) {
	t.Helper()
	got, err := readRestoredNode(context.Background(), engine, tree, user, treeType)
	require.NoError(t, err)
	require.Equal(t, want, got, "user %s in tree %s", user, tree)
}

// requireAbsent fails t unless engine reports user not found in tree.
func requireAbsent(t *testing.T, engine TreeInspector, tree, user string) {
	t.Helper()
	_, err := engine.GetPosition(context.Background(), tree, user)
	var engineErr *EngineError
	require.ErrorAs(t, err, &engineErr, "position of %s", user)
	require.Equal(t, engineCodeUserNotFound, engineErr.Code, "error code for %s", user)
}
