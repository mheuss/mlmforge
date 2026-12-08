package networkengine

import (
	"context"
	"fmt"
	"testing"
)

// countingReader counts the engine reads a TreeView load makes.
type countingReader struct {
	treeReader
	calls int
}

func (c *countingReader) GetSubtree(ctx context.Context, structure, userID string) ([]SubtreeNode, error) {
	c.calls++
	return c.treeReader.GetSubtree(ctx, structure, userID)
}

func (c *countingReader) GetSponsorUpline(ctx context.Context, structure, userID string, depth uint32) ([]EngineNode, error) {
	c.calls++
	return c.treeReader.GetSponsorUpline(ctx, structure, userID, depth)
}

func TestPlacementParity_WedgeTree(t *testing.T) {
	cases := []struct {
		mode  RemovalMode
		kinds map[string]int
	}{
		{RemovalPromoteEarliest, map[string]int{StepDetachNode: 1, StepMove: 2, StepSetSponsor: 2}},
		{RemovalHoldingTank, map[string]int{StepDetachSubtree: 1}},
	}
	for _, tc := range cases {
		t.Run(string(tc.mode), func(t *testing.T) {
			oracle, subject, _ := startParityWorkers(t)
			p := newParityPair(treeTypeMatrix, 2, oracle, subject, "wedge")
			buildWedge(t, p)
			p.compare(t, "after building the wedge")
			ctx := context.Background()
			target := measureUser(1)

			reads := &countingReader{treeReader: subject}
			v, err := loadTreeView(ctx, reads, p.structure, target, p.width)
			if err != nil {
				t.Fatalf("load the wedge view: %v", err)
			}
			if reads.calls != 2 {
				t.Errorf("planning read the engine %d times, want 2", reads.calls)
			}
			steps, err := planRemoval(v, p.policy, target, tc.mode)
			if err != nil {
				t.Fatalf("plan the wedge removal: %v", err)
			}
			kinds := map[string]int{}
			for _, s := range steps {
				kinds[s.Kind]++
			}
			if fmt.Sprint(kinds) != fmt.Sprint(tc.kinds) {
				t.Errorf("plan step kinds = %v, want %v", kinds, tc.kinds)
			}

			op := parityOp{kind: parityRemove, user: target, mode: tc.mode}
			if err := p.applyOracle(op); err != nil {
				t.Fatalf("oracle wedge removal: %v", err)
			}
			if err := p.applySubject(op); err != nil {
				t.Fatalf("subject wedge removal: %v", err)
			}
			p.compare(t, "after the wedge removal")
		})
	}
}

// buildWedge places the 16,383-node width-2 wedge on both workers, every node sponsored by its parent.
func buildWedge(t *testing.T, p *parityPair) {
	t.Helper()
	ctx := context.Background()
	m := matrixShape{width: 2}
	p.root = measureUser(0)
	for _, e := range []*EngineClient{p.oracle, p.subject} {
		if err := p.create(e); err != nil {
			t.Fatalf("create the wedge: %v", err)
		}
	}
	if err := p.oracle.AddRoot(ctx, p.structure, p.root, 1); err != nil {
		t.Fatalf("oracle wedge root: %v", err)
	}
	cs := NewChangeSet().Root(p.root, 1)
	for i := 1; i < wedgeNodes; i++ {
		parent, pos := measureUser(m.parent(i)), m.position(i)
		if err := p.oracle.AddNodeAt(ctx, p.structure, measureUser(i), parent, parent, pos, 1); err != nil {
			t.Fatalf("oracle wedge node %d: %v", i, err)
		}
		cs.Place(measureUser(i), parent, &pos, parent, 1)
	}
	if _, err := p.subject.ApplyChange(ctx, p.structure, cs.Steps(), "wedge-build"); err != nil {
		t.Fatalf("subject wedge build: %v", err)
	}
}
