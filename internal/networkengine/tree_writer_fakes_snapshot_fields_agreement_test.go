package networkengine

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFakeWriterEngine_RefusesAnotherSnapshotFormatAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	for _, format := range []int{0, 1, 3} {
		t.Run(fmt.Sprint(format), func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			agreementRooted(treeTypeUnilevel)(t, client)
			agreementRooted(treeTypeUnilevel)(t, fake)

			workerErr := client.RestoreSnapshot(ctx, restoredTree, format, treeTypeUnilevel, json.RawMessage(`[]`))
			fakeErr := fake.RestoreSnapshot(ctx, restoredTree, format, treeTypeUnilevel, json.RawMessage(`[]`))
			workerHeld := client.RestoreSnapshot(ctx, writerTree, format, treeTypeUnilevel, json.RawMessage(`[]`))
			fakeHeld := fake.RestoreSnapshot(ctx, writerTree, format, treeTypeUnilevel, json.RawMessage(`[]`))

			want := fmt.Sprintf("INVALID_PARAMS: snapshot format is %d; this worker restores format 2", format)
			assert.Equal(t, want, engineErrorOf(workerErr), "the worker's answer")
			assert.Equal(t, want, engineErrorOf(fakeErr), "the fake's answer")
			assert.Equal(t, engineCodeTreeExists, engineCodeOf(workerHeld), "the worker's answer for a held name")
			assert.Equal(t, engineErrorOf(workerHeld), engineErrorOf(fakeHeld), "the fake's answer for a held name")
			assert.NotContains(t, fake.trees, restoredTree)
		})
	}
}

func TestFakeWriterEngine_RefusesAnotherTreeTypesKeyAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		treeType string
		added    map[string]string
		named    string
	}{
		{"unilevel with slots", treeTypeUnilevel, map[string]string{"slots": `{}`}, "slots"},
		{"unilevel with slots and width", treeTypeUnilevel, map[string]string{"width": `2`, "slots": `{}`}, "slots, width"},
		{"unilevel with a width that is no number", treeTypeUnilevel, map[string]string{"width": `"x"`}, "width"},
		{"binary with width", treeTypeBinary, map[string]string{"width": `2`}, "width"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := "INVALID_PARAMS: snapshot data carries fields a " + tc.treeType + " snapshot does not have: " + tc.named
			engines := map[string]removalAgreementEngine{"worker": startWorker(t), "fake": newFakeWriterEngine()}
			for label, e := range engines {
				agreementRooted(tc.treeType)(t, e)
				taken, err := e.TakeSnapshot(ctx, writerTree)
				require.NoError(t, err)
				var tree map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(taken.Data, &tree))
				for key, value := range tc.added {
					tree[key] = json.RawMessage(value)
				}
				data, err := json.Marshal(tree)
				require.NoError(t, err)

				restoreErr := e.RestoreSnapshot(ctx, restoredTree, taken.Format, taken.TreeType, data)
				assert.Equal(t, want, engineErrorOf(restoreErr), "%s restore", label)
				_, err = e.TakeSnapshot(ctx, restoredTree)
				assert.Equal(t, "STRUCTURE_NOT_FOUND", engineCodeOf(err), "%s take_snapshot of the refused name", label)
			}
		})
	}
}

func TestFakeWriterEngine_TreeFieldListsMatchTheWorkersSnapshots(t *testing.T) {
	ctx := context.Background()
	for treeType, fields := range workerTreeFields {
		t.Run(treeType, func(t *testing.T) {
			client := startWorker(t)
			agreementRooted(treeType)(t, client)
			taken, err := client.TakeSnapshot(ctx, writerTree)
			require.NoError(t, err)
			var tree map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(taken.Data, &tree))
			assert.Equal(t, slices.Sorted(slices.Values(fields)), slices.Sorted(maps.Keys(tree)),
				"workerTreeFields against the top-level keys of the worker's %s snapshot", treeType)
		})
	}
}

func TestFakeWriterEngine_TreeFieldListsMatchTheWorkersPopulatedSnapshots(t *testing.T) {
	ctx := context.Background()
	for treeType, fields := range workerTreeFields {
		t.Run(treeType, func(t *testing.T) {
			client := startWorker(t)
			agreementWithChild(treeType)(t, client)
			taken, err := client.TakeSnapshot(ctx, writerTree)
			require.NoError(t, err)
			var tree map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(taken.Data, &tree))
			var arena struct {
				Index map[string]int `json:"index"`
			}
			require.NoError(t, json.Unmarshal(tree["arena"], &arena), "the worker's %s arena", treeType)
			assert.Len(t, arena.Index, 2, "live nodes in the worker's %s snapshot", treeType)
			assert.Equal(t, slices.Sorted(slices.Values(fields)), slices.Sorted(maps.Keys(tree)),
				"workerTreeFields against the top-level keys of the worker's populated %s snapshot", treeType)
		})
	}
}

func TestFakeWriterEngine_IgnoresAKeyNoTreeTypeOwnsAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
		for key, value := range map[string]string{"junk": `[[1]]`, "holding_tank": `"not a tank"`, "spillover": `"sideways"`} {
			t.Run(treeType+" "+key, func(t *testing.T) {
				engines := map[string]removalAgreementEngine{"worker": startWorker(t), "fake": newFakeWriterEngine()}
				for label, e := range engines {
					agreementRooted(treeType)(t, e)
					taken, err := e.TakeSnapshot(ctx, writerTree)
					require.NoError(t, err)
					var tree map[string]json.RawMessage
					require.NoError(t, json.Unmarshal(taken.Data, &tree))
					tree[key] = json.RawMessage(value)
					data, err := json.Marshal(tree)
					require.NoError(t, err)

					assert.NoError(t, e.RestoreSnapshot(ctx, restoredTree, taken.Format, taken.TreeType, data), "%s restore", label)
				}
			})
		}
	}
}
