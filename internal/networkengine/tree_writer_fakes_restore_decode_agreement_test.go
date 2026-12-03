package networkengine

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// editTopLevel sets a top-level field of snapshot data to value, or removes it when value is nil, keeping the key order.
func editTopLevel(t *testing.T, data json.RawMessage, field string, value json.RawMessage) json.RawMessage {
	t.Helper()
	require.True(t, value == nil || len(value) > 0, "the new value for %q is empty but not nil", field)
	dec := json.NewDecoder(bytes.NewReader(data))
	open, err := dec.Token()
	require.NoError(t, err)
	require.Equal(t, json.Delim('{'), open, "the snapshot data's first token")
	var out bytes.Buffer
	out.WriteByte('{')
	found := false
	for dec.More() {
		key, err := dec.Token()
		require.NoError(t, err)
		var raw json.RawMessage
		require.NoError(t, dec.Decode(&raw))
		if key == field {
			found = true
			if value == nil {
				continue
			}
			raw = value
		}
		if out.Len() > 1 {
			out.WriteByte(',')
		}
		name, err := json.Marshal(key)
		require.NoError(t, err)
		out.Write(name)
		out.WriteByte(':')
		out.Write(raw)
	}
	require.True(t, found, "the snapshot data's top-level fields hold %q", field)
	out.WriteByte('}')
	return out.Bytes()
}

// topLevelKeys lists snapshot data's top-level keys in the order they appear.
func topLevelKeys(t *testing.T, data json.RawMessage) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	open, err := dec.Token()
	require.NoError(t, err)
	require.Equal(t, json.Delim('{'), open, "the snapshot data's first token")
	var keys []string
	for dec.More() {
		key, err := dec.Token()
		require.NoError(t, err)
		keys = append(keys, key.(string))
		var skip json.RawMessage
		require.NoError(t, dec.Decode(&skip))
	}
	return keys
}

// topLevelValue returns a top-level field of snapshot data.
func topLevelValue(t *testing.T, data json.RawMessage, field string) json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fields))
	require.Contains(t, fields, field, "the snapshot data's top-level fields")
	return fields[field]
}

// setWorkerNodeField sets field on user's node in worker snapshot data, keeping the top-level and node key order.
func setWorkerNodeField(t *testing.T, data json.RawMessage, user, field string, value json.RawMessage) json.RawMessage {
	t.Helper()
	var arena struct {
		Nodes    []json.RawMessage `json:"nodes"`
		Index    map[string]int    `json:"index"`
		FreeList json.RawMessage   `json:"free_list"`
		Root     json.RawMessage   `json:"root"`
	}
	dec := json.NewDecoder(bytes.NewReader(topLevelValue(t, data, "arena")))
	dec.DisallowUnknownFields()
	require.NoError(t, dec.Decode(&arena), "the worker's arena")
	slot, ok := arena.Index[user]
	require.True(t, ok, "the worker's index holds %s", user)
	arena.Nodes[slot] = editTopLevel(t, arena.Nodes[slot], field, value)
	encoded, err := json.Marshal(arena)
	require.NoError(t, err)
	return editTopLevel(t, data, "arena", encoded)
}

// setFakeNodeField sets field on user's node in fake snapshot data, or removes it when value is nil.
func setFakeNodeField(t *testing.T, data json.RawMessage, user, field string, value json.RawMessage) json.RawMessage {
	t.Helper()
	var nodes map[string]map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(topLevelValue(t, data, "nodes"), &nodes))
	require.Contains(t, nodes, user, "the fake's nodes")
	require.Contains(t, nodes[user], field, "the fake's node fields")
	if value == nil {
		delete(nodes[user], field)
	} else {
		nodes[user][field] = value
	}
	encoded, err := json.Marshal(nodes)
	require.NoError(t, err)
	return editTopLevel(t, data, "nodes", encoded)
}

// snapshotEdit changes one engine's snapshot data.
type snapshotEdit func(t *testing.T, data json.RawMessage) json.RawMessage

// twinEdit makes one change to the worker's snapshot data and the same change to the fake's.
type twinEdit struct{ worker, fake snapshotEdit }

// editTop sets a top-level field to the JSON value on both engines.
func editTop(field, value string) twinEdit {
	edit := func(t *testing.T, data json.RawMessage) json.RawMessage {
		return editTopLevel(t, data, field, json.RawMessage(value))
	}
	return twinEdit{edit, edit}
}

// dropTopField removes a top-level field on both engines.
func dropTopField(field string) twinEdit {
	edit := func(t *testing.T, data json.RawMessage) json.RawMessage {
		return editTopLevel(t, data, field, nil)
	}
	return twinEdit{edit, edit}
}

// replaceData replaces the whole snapshot data with the JSON value on both engines.
func replaceData(value string) twinEdit {
	edit := func(*testing.T, json.RawMessage) json.RawMessage { return json.RawMessage(value) }
	return twinEdit{edit, edit}
}

// dropArena removes the worker's arena and the fake's node map.
func dropArena() twinEdit {
	return twinEdit{worker: dropTopField("arena").worker, fake: dropTopField("nodes").fake}
}

// setTankEntryField sets a field of the first holding tank entry, or removes it when value is nil, keeping the key order.
func setTankEntryField(t *testing.T, data json.RawMessage, field string, value json.RawMessage) json.RawMessage {
	t.Helper()
	var tank []json.RawMessage
	require.NoError(t, json.Unmarshal(topLevelValue(t, data, "holding_tank"), &tank))
	require.NotEmpty(t, tank, "the holding tank")
	tank[0] = editTopLevel(t, tank[0], field, value)
	encoded, err := json.Marshal(tank)
	require.NoError(t, err)
	return editTopLevel(t, data, "holding_tank", encoded)
}

// editTankEntry sets a field of the first holding tank entry to the JSON value on both engines.
func editTankEntry(field, value string) twinEdit {
	edit := func(t *testing.T, data json.RawMessage) json.RawMessage {
		return setTankEntryField(t, data, field, json.RawMessage(value))
	}
	return twinEdit{edit, edit}
}

// dropTankField removes a field of the first holding tank entry on both engines.
func dropTankField(field string) twinEdit {
	edit := func(t *testing.T, data json.RawMessage) json.RawMessage {
		return setTankEntryField(t, data, field, nil)
	}
	return twinEdit{edit, edit}
}

// editNode sets a field of user's node to the JSON value on both engines.
func editNode(user, field, value string) twinEdit {
	return twinEdit{
		worker: func(t *testing.T, data json.RawMessage) json.RawMessage {
			return setWorkerNodeField(t, data, user, field, json.RawMessage(value))
		},
		fake: func(t *testing.T, data json.RawMessage) json.RawMessage {
			return setFakeNodeField(t, data, user, field, json.RawMessage(value))
		},
	}
}

// nullRecruitList sets user's recruit list to null on both engines.
func nullRecruitList(user string) twinEdit {
	return twinEdit{
		worker: func(t *testing.T, data json.RawMessage) json.RawMessage {
			return setWorkerNodeField(t, data, user, "sponsored", json.RawMessage("null"))
		},
		fake: func(t *testing.T, data json.RawMessage) json.RawMessage {
			t.Helper()
			var lists map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(topLevelValue(t, data, "sponsored"), &lists))
			lists[user] = json.RawMessage("null")
			encoded, err := json.Marshal(lists)
			require.NoError(t, err)
			return editTopLevel(t, data, "sponsored", encoded)
		},
	}
}

// dropNode removes a field from user's node on both engines.
func dropNode(user, field string) twinEdit {
	return twinEdit{
		worker: func(t *testing.T, data json.RawMessage) json.RawMessage {
			return setWorkerNodeField(t, data, user, field, nil)
		},
		fake: func(t *testing.T, data json.RawMessage) json.RawMessage {
			return setFakeNodeField(t, data, user, field, nil)
		},
	}
}

// breakID respells user's ID as a non-UUID on both engines.
func breakID(user string) twinEdit {
	edit := func(t *testing.T, data json.RawMessage) json.RawMessage {
		return respellIDs(t, data, []string{user}, func(string) string { return "not-a-uuid" })
	}
	return twinEdit{edit, edit}
}

// respellUser gives user the spelling to, everywhere the snapshot names it.
func respellUser(user, to string) twinEdit {
	edit := func(t *testing.T, data json.RawMessage) json.RawMessage {
		return respellIDs(t, data, []string{user}, func(string) string { return to })
	}
	return twinEdit{edit, edit}
}

// allEdits applies edits in turn.
func allEdits(edits ...twinEdit) twinEdit {
	apply := func(pick func(twinEdit) snapshotEdit) snapshotEdit {
		return func(t *testing.T, data json.RawMessage) json.RawMessage {
			for _, e := range edits {
				data = pick(e)(t, data)
			}
			return data
		}
	}
	return twinEdit{
		worker: apply(func(e twinEdit) snapshotEdit { return e.worker }),
		fake:   apply(func(e twinEdit) snapshotEdit { return e.fake }),
	}
}

// takeBoth builds the restore-row tree on the worker and the fake and returns each one's snapshot data.
func takeBoth(t *testing.T, client, fake removalAgreementEngine, treeType string) (json.RawMessage, json.RawMessage) {
	t.Helper()
	ctx := context.Background()
	idRestoreSetup(t, client, treeType)
	idRestoreSetup(t, fake, treeType)
	workerTaken, err := client.TakeSnapshot(ctx, writerTree)
	require.NoError(t, err)
	fakeTaken, err := fake.TakeSnapshot(ctx, writerTree)
	require.NoError(t, err)
	return workerTaken.Data, fakeTaken.Data
}

// requireDecodeRefusalsAgree requires the worker to refuse at decode with want, and the fake to agree with the worker.
func requireDecodeRefusalsAgree(t *testing.T, want string, workerErr, fakeErr error) {
	t.Helper()
	var workerRefusal *EngineError
	require.ErrorAs(t, workerErr, &workerRefusal, "the worker's answer")
	require.Equal(t, "INVALID_PARAMS", workerRefusal.Code, "the worker's code")
	require.Regexp(t, `^`+regexp.QuoteMeta(want)+snapshotPositionNote, workerRefusal.Message, "the worker's message")
	requireRefusalsAgree(t, workerErr, fakeErr)
}

func TestEditTopLevel_KeepsTheKeyOrder(t *testing.T) {
	data := json.RawMessage(`{"arena":{"b":1,"a":2},"width":3,"spillover":"breadth_first"}`)

	assert.Equal(t, `{"arena":{"b":1,"a":2},"width":null,"spillover":"breadth_first"}`,
		string(editTopLevel(t, data, "width", json.RawMessage("null"))))
	assert.Equal(t, `{"arena":{"b":1,"a":2},"spillover":"breadth_first"}`, string(editTopLevel(t, data, "width", nil)))
	assert.Equal(t, []string{"arena", "width", "spillover"}, topLevelKeys(t, data))
}

func TestEditNode_SetsOneNodeFieldOnEachEngine(t *testing.T) {
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
		t.Run(treeType, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			workerData, fakeData := takeBoth(t, client, fake, treeType)

			edit := editNode(idRestoreChild, "depth", "null")
			workerEdited := edit.worker(t, workerData)
			fakeEdited := edit.fake(t, fakeData)

			assert.Equal(t, topLevelKeys(t, workerData), topLevelKeys(t, workerEdited), "the worker's top-level key order")
			type rawArena struct {
				Nodes []json.RawMessage `json:"nodes"`
				Index map[string]int    `json:"index"`
			}
			var before, after rawArena
			require.NoError(t, json.Unmarshal(topLevelValue(t, workerData, "arena"), &before))
			require.NoError(t, json.Unmarshal(topLevelValue(t, workerEdited, "arena"), &after))
			child, root := after.Index[idRestoreChild], after.Index[idRestoreRoot]
			assert.Equal(t, topLevelKeys(t, before.Nodes[child]), topLevelKeys(t, after.Nodes[child]), "the worker's node key order")
			assert.Equal(t, "null", string(topLevelValue(t, after.Nodes[child], "depth")), "the worker's edited depth")
			assert.Equal(t, "0", string(topLevelValue(t, after.Nodes[root], "depth")), "the worker's root depth")
			var nodes map[string]map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(topLevelValue(t, fakeEdited, "nodes"), &nodes))
			assert.Equal(t, "null", string(nodes[idRestoreChild]["depth"]), "the fake's edited depth")
			assert.Equal(t, "0", string(nodes[idRestoreRoot]["depth"]), "the fake's root depth")
		})
	}
}

func TestDecodeRowEdits_LeaveAnUnchangedSnapshotRestorable(t *testing.T) {
	ctx := context.Background()
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
		t.Run(treeType, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			workerData, fakeData := takeBoth(t, client, fake, treeType)
			var arena struct {
				Nodes []json.RawMessage `json:"nodes"`
				Index map[string]int    `json:"index"`
			}
			require.NoError(t, json.Unmarshal(topLevelValue(t, workerData, "arena"), &arena))
			child := arena.Nodes[arena.Index[idRestoreChild]]
			require.Equal(t, "1", string(topLevelValue(t, child, "depth")), "the worker's taken child depth")
			require.Equal(t, "200", string(topLevelValue(t, child, "enrolled_at")), "the worker's taken child enrolled_at")
			var nodes map[string]map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(topLevelValue(t, fakeData, "nodes"), &nodes))
			require.Equal(t, "1", string(nodes[idRestoreChild]["depth"]), "the fake's taken child depth")
			require.Equal(t, "200", string(nodes[idRestoreChild]["enrolled_at"]), "the fake's taken child enrolled_at")
			unchanged := allEdits(editNode(idRestoreChild, "depth", "1"), editNode(idRestoreChild, "enrolled_at", "200"))
			keepArena := func(t *testing.T, data json.RawMessage) json.RawMessage {
				return editTopLevel(t, data, "arena", topLevelValue(t, data, "arena"))
			}

			workerEdited := keepArena(t, unchanged.worker(t, workerData))
			fakeEdited := unchanged.fake(t, fakeData)

			require.NoError(t, client.RestoreSnapshot(ctx, restoredTree, treeType, workerEdited), "the worker's restore")
			require.NoError(t, fake.RestoreSnapshot(ctx, restoredTree, treeType, fakeEdited), "the fake's restore")
		})
	}
}

func TestFakeWriterEngine_RefusesAnUnknownTreeTypeAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, treeType, data, want string }{
		{"bogus with object data", "bogus", `{}`, "INVALID_PARAMS: unknown tree_type: bogus"},
		{"bogus with array data", "bogus", `[]`, "INVALID_PARAMS: unknown tree_type: bogus"},
		{"board_plan with array data", "board_plan", `[]`,
			"INVALID_PARAMS: board plan snapshot data is a JSON array, not an object"},
		{"streamline with array data", "streamline", `[]`,
			"INVALID_PARAMS: streamline snapshot data is a JSON array, not an object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()

			workerErr := client.RestoreSnapshot(ctx, restoredTree, tc.treeType, json.RawMessage(tc.data))
			fakeErr := fake.RestoreSnapshot(ctx, restoredTree, tc.treeType, json.RawMessage(tc.data))

			require.Equal(t, tc.want, engineErrorOf(workerErr), "the worker's answer")
			assert.Equal(t, engineErrorOf(workerErr), engineErrorOf(fakeErr), "the fake's answer")
			assert.NotContains(t, fake.trees, restoredTree)
		})
	}
	t.Run("bogus with a user under two spellings", func(t *testing.T) {
		client := startWorker(t)
		fake := newFakeWriterEngine()
		workerData, fakeData := twoSpellingsSnapshots(t, client, fake, treeTypeUnilevel)

		workerErr := client.RestoreSnapshot(ctx, restoredTree, "bogus", workerData)
		fakeErr := fake.RestoreSnapshot(ctx, restoredTree, "bogus", fakeData)

		require.Equal(t, "INVALID_PARAMS: unknown tree_type: bogus", engineErrorOf(workerErr), "the worker's answer")
		assert.Equal(t, engineErrorOf(workerErr), engineErrorOf(fakeErr), "the fake's answer")
		assert.NotContains(t, fake.trees, restoredTree)
	})
}

// snapshotDecodeFault is a snapshot edit the worker refuses at decode, with its refusal up to " at line".
type snapshotDecodeFault struct {
	name, treeType string
	edit           twinEdit
	want           string
}

var snapshotDecodeFaults = []snapshotDecodeFault{
	{"unilevel node depth null", treeTypeUnilevel, editNode(idRestoreChild, "depth", "null"),
		"failed to deserialize unilevel snapshot: invalid type: null, expected u32"},
	{"binary node depth null", treeTypeBinary, editNode(idRestoreChild, "depth", "null"),
		"failed to deserialize binary snapshot: invalid type: null, expected u32"},
	{"matrix node depth null", treeTypeMatrix, editNode(idRestoreChild, "depth", "null"),
		"failed to deserialize matrix snapshot: invalid type: null, expected u32"},
	{"unilevel node enrolled_at null", treeTypeUnilevel, editNode(idRestoreChild, "enrolled_at", "null"),
		"failed to deserialize unilevel snapshot: invalid type: null, expected i64"},
	{"binary node enrolled_at null", treeTypeBinary, editNode(idRestoreChild, "enrolled_at", "null"),
		"failed to deserialize binary snapshot: invalid type: null, expected i64"},
	{"matrix node enrolled_at null", treeTypeMatrix, editNode(idRestoreChild, "enrolled_at", "null"),
		"failed to deserialize matrix snapshot: invalid type: null, expected i64"},
	{"matrix width -1", treeTypeMatrix, editTop("width", "-1"),
		"failed to deserialize matrix snapshot: invalid value: integer `-1`, expected u8"},
	{"matrix width null", treeTypeMatrix, editTop("width", "null"),
		"failed to deserialize matrix snapshot: invalid type: null, expected u8"},
	{"matrix width 256", treeTypeMatrix, editTop("width", "256"),
		"failed to deserialize matrix snapshot: invalid value: integer `256`, expected u8"},
	{"matrix spillover sideways", treeTypeMatrix, editTop("spillover", `"sideways"`),
		"failed to deserialize matrix snapshot: unknown variant `sideways`, expected `breadth_first` or `depth_first`"},
	{"matrix spillover null", treeTypeMatrix, editTop("spillover", "null"),
		"failed to deserialize matrix snapshot: expected value"},
	{"matrix spillover missing", treeTypeMatrix, dropTopField("spillover"),
		"failed to deserialize matrix snapshot: missing field `spillover`"},
	{"matrix slots missing", treeTypeMatrix, dropTopField("slots"),
		"failed to deserialize matrix snapshot: missing field `slots`"},
	{"matrix holding_tank missing", treeTypeMatrix, dropTopField("holding_tank"),
		"failed to deserialize matrix snapshot: missing field `holding_tank`"},
	{"binary slots null", treeTypeBinary, editTop("slots", "null"),
		"failed to deserialize binary snapshot: invalid type: null, expected a map"},
	{"binary slots 5", treeTypeBinary, editTop("slots", "5"),
		"failed to deserialize binary snapshot: invalid type: integer `5`, expected a map"},
	{"matrix slots null", treeTypeMatrix, editTop("slots", "null"),
		"failed to deserialize matrix snapshot: invalid type: null, expected a map"},
	{"matrix holding_tank null", treeTypeMatrix, editTop("holding_tank", "null"),
		"failed to deserialize matrix snapshot: invalid type: null, expected a sequence"},
	{"binary slots true", treeTypeBinary, editTop("slots", "true"),
		"failed to deserialize binary snapshot: invalid type: boolean `true`, expected a map"},
	{"binary slots string", treeTypeBinary, editTop("slots", `"x"`),
		`failed to deserialize binary snapshot: invalid type: string "x", expected a map`},
	{"binary slots sequence", treeTypeBinary, editTop("slots", "[]"),
		"failed to deserialize binary snapshot: invalid type: sequence, expected a map"},
	{"binary slots 1.5", treeTypeBinary, editTop("slots", "1.5"),
		"failed to deserialize binary snapshot: invalid type: number, expected a map"},
	{"binary slots u64 max", treeTypeBinary, editTop("slots", "18446744073709551615"),
		"failed to deserialize binary snapshot: invalid type: integer `18446744073709551615`, expected a map"},
	{"binary slots -0", treeTypeBinary, editTop("slots", "-0"),
		"failed to deserialize binary snapshot: invalid type: integer `0`, expected a map"},
	{"unilevel node user_id null", treeTypeUnilevel, editNode(idRestoreChild, "user_id", "null"),
		"failed to deserialize unilevel snapshot: invalid type: null, expected a formatted UUID string"},
	{"binary node user_id null", treeTypeBinary, editNode(idRestoreChild, "user_id", "null"),
		"failed to deserialize binary snapshot: invalid type: null, expected a formatted UUID string"},
	{"matrix node user_id null", treeTypeMatrix, editNode(idRestoreChild, "user_id", "null"),
		"failed to deserialize matrix snapshot: invalid type: null, expected a formatted UUID string"},
	{"unilevel node user_id missing", treeTypeUnilevel, dropNode(idRestoreChild, "user_id"),
		"failed to deserialize unilevel snapshot: missing field `user_id`"},
	{"binary node user_id missing", treeTypeBinary, dropNode(idRestoreChild, "user_id"),
		"failed to deserialize binary snapshot: missing field `user_id`"},
	{"matrix node user_id missing", treeTypeMatrix, dropNode(idRestoreChild, "user_id"),
		"failed to deserialize matrix snapshot: missing field `user_id`"},
	{"unilevel node depth missing", treeTypeUnilevel, dropNode(idRestoreChild, "depth"),
		"failed to deserialize unilevel snapshot: missing field `depth`"},
	{"binary node depth missing", treeTypeBinary, dropNode(idRestoreChild, "depth"),
		"failed to deserialize binary snapshot: missing field `depth`"},
	{"matrix node depth missing", treeTypeMatrix, dropNode(idRestoreChild, "depth"),
		"failed to deserialize matrix snapshot: missing field `depth`"},
	{"unilevel node enrolled_at missing", treeTypeUnilevel, dropNode(idRestoreChild, "enrolled_at"),
		"failed to deserialize unilevel snapshot: missing field `enrolled_at`"},
	{"binary node enrolled_at missing", treeTypeBinary, dropNode(idRestoreChild, "enrolled_at"),
		"failed to deserialize binary snapshot: missing field `enrolled_at`"},
	{"matrix node enrolled_at missing", treeTypeMatrix, dropNode(idRestoreChild, "enrolled_at"),
		"failed to deserialize matrix snapshot: missing field `enrolled_at`"},
	{"unilevel data {}", treeTypeUnilevel, replaceData(`{}`),
		"failed to deserialize unilevel snapshot: missing field `arena`"},
	{"binary data {}", treeTypeBinary, replaceData(`{}`),
		"failed to deserialize binary snapshot: missing field `arena`"},
	{"matrix data {}", treeTypeMatrix, replaceData(`{}`),
		"failed to deserialize matrix snapshot: missing field `arena`"},
	{"unilevel arena missing", treeTypeUnilevel, dropArena(),
		"failed to deserialize unilevel snapshot: missing field `arena`"},
	{"binary arena missing", treeTypeBinary, dropArena(),
		"failed to deserialize binary snapshot: missing field `arena`"},
	{"matrix arena missing", treeTypeMatrix, dropArena(),
		"failed to deserialize matrix snapshot: missing field `arena`"},
	{"binary slot entry 5", treeTypeBinary, editTop("slots", `{"0":5}`),
		"failed to deserialize binary snapshot: invalid type: integer `5`, expected an array of length 2"},
	{"binary slot entry null", treeTypeBinary, editTop("slots", `{"0":null}`),
		"failed to deserialize binary snapshot: invalid type: null, expected an array of length 2"},
	{"binary slot entries out of key order", treeTypeBinary, editTop("slots", `{"1":5,"0":null}`),
		"failed to deserialize binary snapshot: invalid type: integer `5`, expected an array of length 2"},
	{"matrix slot entry null", treeTypeMatrix, editTop("slots", `{"0":null}`),
		"failed to deserialize matrix snapshot: invalid type: null, expected a sequence"},
	{"matrix slot entry 5", treeTypeMatrix, editTop("slots", `{"0":5}`),
		"failed to deserialize matrix snapshot: invalid type: integer `5`, expected a sequence"},
	{"matrix tank enrolled_at null", treeTypeMatrix, editTankEntry("enrolled_at", "null"),
		"failed to deserialize matrix snapshot: invalid type: null, expected i64"},
	{"matrix tank enrolled_at missing", treeTypeMatrix, dropTankField("enrolled_at"),
		"failed to deserialize matrix snapshot: missing field `enrolled_at`"},
	{"matrix tank user_id null", treeTypeMatrix, editTankEntry("user_id", "null"),
		"failed to deserialize matrix snapshot: invalid type: null, expected a formatted UUID string"},
	{"matrix tank user_id missing", treeTypeMatrix, dropTankField("user_id"),
		"failed to deserialize matrix snapshot: missing field `user_id`"},
	{"matrix tank entry null", treeTypeMatrix, editTop("holding_tank", "[null]"),
		"failed to deserialize matrix snapshot: invalid type: null, expected struct HoldingTankEntry"},
}

func TestFakeWriterEngine_RefusesTheFirstOfTwoDecodeFaultsAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	const (
		prefix        = "failed to deserialize matrix snapshot: "
		nullDepth     = prefix + "invalid type: null, expected u32"
		nullEnrolled  = prefix + "invalid type: null, expected i64"
		nullRecruits  = prefix + "invalid type: null, expected a sequence"
		nullUserID    = prefix + "invalid type: null, expected a formatted UUID string"
		nullWidth     = prefix + "invalid type: null, expected u8"
		sideways      = prefix + "unknown variant `sideways`, expected `breadth_first` or `depth_first`"
		nullSlots     = prefix + "invalid type: null, expected a map"
		noWidth       = prefix + "missing field `width`"
		noSpillover   = prefix + "missing field `spillover`"
		noSlots       = prefix + "missing field `slots`"
		badSnapshotID = ""
		lateRoot      = "ffffffff-ffff-4fff-8fff-ffffffffffff"
		lateChild     = "eeeeeeee-ffff-4fff-8fff-ffffffffffff"
	)
	late := respellUser(idRestoreRoot, lateRoot)
	for _, tc := range []struct {
		name string
		edit twinEdit
		want string
	}{
		{"a node ID and its null depth", allEdits(editNode(idRestoreChild, "depth", "null"), breakID(idRestoreChild)),
			badSnapshotID},
		{"a node ID and width", allEdits(breakID(idRestoreOther), editTop("width", "null")), badSnapshotID},
		{"a missing node user_id and its null depth",
			allEdits(dropNode(idRestoreChild, "user_id"), editNode(idRestoreChild, "depth", "null")), nullDepth},
		{"a missing node user_id and its null enrolled_at",
			allEdits(dropNode(idRestoreChild, "user_id"), editNode(idRestoreChild, "enrolled_at", "null")), nullEnrolled},
		{"a missing node user_id and its null recruit list",
			allEdits(dropNode(idRestoreChild, "user_id"), nullRecruitList(idRestoreChild)), nullRecruits},
		{"the root's null recruit list and a child's null user_id",
			allEdits(nullRecruitList(idRestoreRoot), editNode(idRestoreChild, "user_id", "null")), nullRecruits},
		{"the root's null recruit list and a child's missing user_id",
			allEdits(nullRecruitList(idRestoreRoot), dropNode(idRestoreChild, "user_id")), nullRecruits},
		{"the root's null depth and a child's missing user_id",
			allEdits(editNode(idRestoreRoot, "depth", "null"), dropNode(idRestoreChild, "user_id")), nullDepth},
		{"a node ID and its null recruit list",
			allEdits(nullRecruitList(idRestoreChild), breakID(idRestoreChild)), badSnapshotID},
		{"the root's null recruit list and a child's bad user_id",
			allEdits(nullRecruitList(idRestoreRoot), editNode(idRestoreChild, "user_id", `"not-a-uuid"`)), nullRecruits},
		{"a node's null user_id and its null depth",
			allEdits(editNode(idRestoreChild, "user_id", "null"), editNode(idRestoreChild, "depth", "null")), nullUserID},
		{"a node's null user_id and its null recruit list",
			allEdits(editNode(idRestoreChild, "user_id", "null"), nullRecruitList(idRestoreChild)), nullUserID},
		{"the root's null recruit list, and an early-sorting child's bad ID and null recruit list",
			allEdits(nullRecruitList(idRestoreRoot), nullRecruitList(idRestoreChild),
				respellUser(idRestoreChild, "0-not-a-uuid")), nullRecruits},
		{"a late-sorting root's null recruit list and a child's null depth",
			allEdits(late, nullRecruitList(lateRoot), editNode(idRestoreChild, "depth", "null")), nullRecruits},
		{"a late-sorting root's null recruit list and a child's missing user_id",
			allEdits(late, nullRecruitList(lateRoot), dropNode(idRestoreChild, "user_id")), nullRecruits},
		{"a late-sorting root's bad user_id and a child's null depth",
			allEdits(late, editNode(lateRoot, "user_id", `"not-a-uuid"`), editNode(idRestoreChild, "depth", "null")),
			badSnapshotID},
		{"a late-sorting root's null depth and a child's missing depth",
			allEdits(late, editNode(lateRoot, "depth", "null"), dropNode(idRestoreChild, "depth")), nullDepth},
		{"a late-sorting child's null recruit list and another node's null depth",
			allEdits(respellUser(idRestoreChild, lateChild), nullRecruitList(lateChild),
				editNode(idRestoreOther, "depth", "null")), nullRecruits},
		{"a node ID and another node's null user_id",
			allEdits(breakID(idRestoreChild), editNode(idRestoreOther, "user_id", "null")), badSnapshotID},
		{"a node ID and another node's missing user_id",
			allEdits(breakID(idRestoreChild), dropNode(idRestoreOther, "user_id")), badSnapshotID},
		{"node depth and width", allEdits(editNode(idRestoreChild, "depth", "null"), editTop("width", "null")), nullDepth},
		{"width and spillover", allEdits(editTop("width", "null"), editTop("spillover", `"sideways"`)), nullWidth},
		{"spillover and slots", allEdits(editTop("spillover", `"sideways"`), editTop("slots", "null")), sideways},
		{"slots and holding_tank", allEdits(editTop("slots", "null"), editTop("holding_tank", "null")), nullSlots},
		{"width and a tank ID", allEdits(breakID(idRestoreTank), editTop("width", "null")), nullWidth},
		{"a tank ID and a missing spillover", allEdits(breakID(idRestoreTank), dropTopField("spillover")), badSnapshotID},
		{"a tank ID and its null enrolled_at",
			allEdits(breakID(idRestoreTank), editTankEntry("enrolled_at", "null")), badSnapshotID},
		{"a tank ID and its missing enrolled_at",
			allEdits(breakID(idRestoreTank), dropTankField("enrolled_at")), badSnapshotID},
		{"a tank sponsor ID and its null enrolled_at",
			allEdits(editTankEntry("sponsor_user_id", `"not-a-uuid"`), editTankEntry("enrolled_at", "null")), badSnapshotID},
		{"a missing tank user_id and its sponsor ID",
			allEdits(dropTankField("user_id"), editTankEntry("sponsor_user_id", `"not-a-uuid"`)), badSnapshotID},
		{"width and a missing holding_tank", allEdits(editTop("width", "null"), dropTopField("holding_tank")), nullWidth},
		{"a missing arena and width", allEdits(dropArena(), editTop("width", "null")), nullWidth},
		{"missing width and spillover", allEdits(dropTopField("width"), dropTopField("spillover")), noWidth},
		{"missing spillover and slots", allEdits(dropTopField("spillover"), dropTopField("slots")), noSpillover},
		{"missing slots and holding_tank", allEdits(dropTopField("slots"), dropTopField("holding_tank")), noSlots},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			workerData, fakeData := takeBoth(t, client, fake, treeTypeMatrix)
			require.Equal(t, []string{"arena", "width", "spillover", "slots", "holding_tank"}, topLevelKeys(t, workerData),
				"the worker's snapshot key order")

			workerErr := client.RestoreSnapshot(ctx, restoredTree, treeTypeMatrix, tc.edit.worker(t, workerData))
			fakeErr := fake.RestoreSnapshot(ctx, restoredTree, treeTypeMatrix, tc.edit.fake(t, fakeData))

			if tc.want == badSnapshotID {
				requireSnapshotIDRefusalsAgree(t, treeTypeMatrix, workerErr, fakeErr)
			} else {
				requireDecodeRefusalsAgree(t, tc.want, workerErr, fakeErr)
			}
			assert.NotContains(t, fake.trees, restoredTree)
		})
	}
}

func TestFakeWriterEngine_RefusesDepthFirstSpilloverAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	const depthFirst = "INCONSISTENT_SNAPSHOT: the tree declares depth-first spillover; this engine places breadth-first"
	for _, tc := range []struct {
		name         string
		twoSpellings bool
		edit         twinEdit
		want         string
	}{
		{"depth_first", false, editTop("spillover", `"depth_first"`), depthFirst},
		{"depth_first and a user under two spellings", true, editTop("spillover", `"depth_first"`), depthFirst},
		{"width 1 and depth_first", false, allEdits(editTop("width", "1"), editTop("spillover", `"depth_first"`)),
			"INCONSISTENT_SNAPSHOT: the tree declares a width of 1; a matrix width is at least 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			var workerData, fakeData json.RawMessage
			if tc.twoSpellings {
				workerData, fakeData = twoSpellingsSnapshots(t, client, fake, treeTypeMatrix)
			} else {
				workerData, fakeData = takeBoth(t, client, fake, treeTypeMatrix)
			}

			workerErr := client.RestoreSnapshot(ctx, restoredTree, treeTypeMatrix, tc.edit.worker(t, workerData))
			fakeErr := fake.RestoreSnapshot(ctx, restoredTree, treeTypeMatrix, tc.edit.fake(t, fakeData))

			require.Equal(t, tc.want, engineErrorOf(workerErr), "the worker's answer")
			assert.Equal(t, engineErrorOf(workerErr), engineErrorOf(fakeErr), "the fake's answer")
			assert.NotContains(t, fake.trees, restoredTree)
		})
	}
}

func TestFakeWriterEngine_RefusesASnapshotDecodeFaultAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	for _, tc := range snapshotDecodeFaults {
		t.Run(tc.name, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			workerData, fakeData := takeBoth(t, client, fake, tc.treeType)

			workerErr := client.RestoreSnapshot(ctx, restoredTree, tc.treeType, tc.edit.worker(t, workerData))
			fakeErr := fake.RestoreSnapshot(ctx, restoredTree, tc.treeType, tc.edit.fake(t, fakeData))

			requireDecodeRefusalsAgree(t, tc.want, workerErr, fakeErr)
			assert.NotContains(t, fake.trees, restoredTree)
		})
	}
}

func TestFakeWriterEngine_RefusesASnapshotDecodeFaultBeforeTwoSpellings(t *testing.T) {
	ctx := context.Background()
	for _, tc := range snapshotDecodeFaults {
		t.Run(tc.name, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			workerData, fakeData := twoSpellingsSnapshots(t, client, fake, tc.treeType)

			workerErr := client.RestoreSnapshot(ctx, restoredTree, tc.treeType, tc.edit.worker(t, workerData))
			fakeErr := fake.RestoreSnapshot(ctx, restoredTree, tc.treeType, tc.edit.fake(t, fakeData))

			requireDecodeRefusalsAgree(t, tc.want, workerErr, fakeErr)
			assert.NotContains(t, fake.trees, restoredTree)
		})
	}
}
