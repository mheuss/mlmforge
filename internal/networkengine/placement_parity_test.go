package networkengine

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

const (
	paritySeeds = 200
	parityOps   = 60
)

func TestPlacementParity_V1MatchesTodaysEngine(t *testing.T) {
	start := time.Now()
	var completed atomic.Int64
	t.Cleanup(func() {
		t.Logf("parity: %d seeds of %d operations completed across the tree types, wall time %s", completed.Load(), parityOps, time.Since(start).Round(time.Millisecond))
	})
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
		t.Run(treeType, func(t *testing.T) {
			t.Parallel()
			oracle, subject, sent := startParityWorkers(t)
			var counts parityCounts
			for seed := range uint64(paritySeeds) {
				width := 2 + int(seed%3)
				p := newParityPair(treeType, width, oracle, subject, fmt.Sprintf("parity-%d", seed))
				runParitySeed(t, p, newParityGen(seed, treeType, width), seed, &counts)
				completed.Add(1)
			}
			counts.requireForced(t, treeType)
			if n := sent.ops["place_from_tank"]; n != 0 {
				t.Errorf("the oracle was sent place_from_tank %d times", n)
			}
		})
	}
}

// runParitySeed runs one seeded sequence of writes on p, comparing after each one.
func runParitySeed(t *testing.T, p *parityPair, gen *parityGen, seed uint64, counts *parityCounts) {
	t.Helper()
	p.start(t)
	lt := indexLive(p.compare(t, fmt.Sprintf("seed %d, after the root", seed)))
	lastTankAccepted := false
	for i := range parityOps {
		op := gen.op(lt)
		at := fmt.Sprintf("seed %d, op %d (%s)", seed, i, op)
		before := *counts
		counts.observe(op, lt, p.width)
		refusal := p.step(t, op, at)
		if refusal != "" {
			counts.ties, counts.deepSearch = before.ties, before.deepSearch
		}
		if refusal == policyCodeHasChildren {
			counts.hasChildren++
		}
		tank := op.kind == parityRemove && refusal == "" && op.mode == RemovalHoldingTank
		if tank && lastTankAccepted {
			counts.tankChains++
		}
		lastTankAccepted = tank
		lt = indexLive(p.compare(t, at))
	}
	p.drop(t)
}
