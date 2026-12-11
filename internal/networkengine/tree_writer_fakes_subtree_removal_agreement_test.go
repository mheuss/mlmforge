package networkengine

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// subtreePlacement is one placement in a removal layout.
type subtreePlacement struct {
	user, parent, sponsor string
	slot                  int
	enrolledAt            int64
}

var (
	tankS  = testUserUUID(51)
	tankT  = testUserUUID(52)
	tankX  = testUserUUID(53)
	tankG  = testUserUUID(54)
	tankC1 = testUserUUID(55)
	tankC0 = testUserUUID(56)
	tankO1 = testUserUUID(57)
	tankO2 = testUserUUID(58)
	tankO3 = testUserUUID(59)
)

// tankSubtreeLayout places X under S with C0 and C1 below it and G below C0.
// O1, O2 and O3 sit outside X's subtree, recruited by G, C1 and X.
var tankSubtreeLayout = []subtreePlacement{
	{tankS, writerRoot, writerRoot, 0, 200},
	{tankT, writerRoot, writerRoot, 1, 210},
	{tankX, tankS, tankS, 0, 300},
	{tankC1, tankX, tankT, 1, 400},
	{tankC0, tankX, tankX, 0, 600},
	{tankG, tankC0, tankC0, 0, 500},
	{tankO3, tankS, tankX, 1, 700},
	{tankO1, tankT, tankG, 0, 710},
	{tankO2, tankT, tankC1, 1, 720},
}

// workerLists returns the recruit map from the worker's snapshot of structure,
// leaving out users with no recruits.
func workerLists(t *testing.T, client *EngineClient, structure string) map[string][]string {
	t.Helper()
	taken, err := client.TakeSnapshot(context.Background(), structure)
	require.NoError(t, err)
	lists := map[string][]string{}
	editWorkerSnapshot(t, taken.Data, func(a *workerArena) {
		for slot, node := range a.Nodes {
			if slices.Contains(a.FreeList, slot) {
				continue
			}
			for _, recruit := range node.Sponsored {
				lists[node.UserID] = append(lists[node.UserID], a.Nodes[recruit].UserID)
			}
		}
	})
	return lists
}
