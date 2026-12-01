package networkengine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Users the snapshot ID rows place. Each ID holds hex letters, so an uppercase spelling changes it.
const (
	idRestoreRoot  = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	idRestoreChild = "bbbbbbbb-cccc-dddd-eeee-ffffffffffff"
	idRestoreOther = "cccccccc-dddd-eeee-ffff-aaaaaaaaaaaa"
	idRestoreTank  = "dddddddd-eeee-ffff-aaaa-bbbbbbbbbbbb"
)

// nonUUIDSnapshotIDs are user IDs that are not UUIDs, each in a different shape.
var nonUUIDSnapshotIDs = []struct{ name, value string }{
	{"malformed", "not-a-uuid"},
	{"empty", ""},
	{"short simple", "abc"},
	{"braced with a stray character", "{" + idRestoreOther + "x}"},
	{"urn with a short last group", "urn:uuid:" + idRestoreOther[:35]},
	{"misplaced hyphen", idRestoreOther[:7] + "-" + idRestoreOther[7:8] + idRestoreOther[9:]},
	{"two groups", "aaaa-bbbb"},
	{"parenthesised", "(" + idRestoreOther + ")"},
	{"non-ASCII character", idRestoreOther[:2] + "é" + idRestoreOther[3:]},
	{"braced simple", "{" + strings.ReplaceAll(idRestoreOther, "-", "") + "}"},
	{"uppercase urn prefix", "URN:UUID:" + idRestoreOther},
	{"urn and braces", "urn:uuid:{" + idRestoreOther + "}"},
	{"leading space", " " + idRestoreOther},
	{"trailing space", idRestoreOther + " "},
}

// snapshotPositionNote is the end of a worker snapshot parse refusal, as a regex.
const snapshotPositionNote = ` at line \d+ column \d+ \(the position counts into the snapshot payload, not the request line\)$`

// snapshotIDPrefix starts the refusal of a treeType snapshot whose ID parse failed.
func snapshotIDPrefix(treeType string) string {
	return "failed to deserialize " + treeType + " snapshot: UUID parsing failed: "
}

// requireSnapshotIDRefusalsAgree requires both engines to refuse a treeType
// snapshot's ID parse with one code and one message prefix.
func requireSnapshotIDRefusalsAgree(t *testing.T, treeType string, workerErr, fakeErr error) {
	t.Helper()
	var workerRefusal, fakeRefusal *EngineError
	require.ErrorAs(t, workerErr, &workerRefusal, "the worker's answer")
	require.ErrorAs(t, fakeErr, &fakeRefusal, "the fake's answer")
	require.Equal(t, "INVALID_PARAMS", workerRefusal.Code, "the worker's code")
	require.Regexp(t, `^`+regexp.QuoteMeta(snapshotIDPrefix(treeType))+`.+`+snapshotPositionNote,
		workerRefusal.Message, "the worker's message")
	assert.Equal(t, workerRefusal.Code, fakeRefusal.Code, "code")
	assert.True(t, strings.HasPrefix(fakeRefusal.Message, snapshotIDPrefix(treeType)),
		"the fake's message %q starts %q", fakeRefusal.Message, snapshotIDPrefix(treeType))
}

// idRestoreSetup builds a treeType tree holding the idRestore users.
func idRestoreSetup(t *testing.T, e removalAgreementEngine, treeType string) {
	t.Helper()
	agreementTree(treeType)(t, e)
	require.NoError(t, e.AddRoot(context.Background(), writerTree, idRestoreRoot, 100))
	placeInSlot(t, e, treeType, idRestoreChild, idRestoreRoot, idRestoreRoot, 0, 200)
	placeInSlot(t, e, treeType, idRestoreOther, idRestoreRoot, idRestoreChild, 1, 300)
	if treeType == treeTypeMatrix {
		placeInSlot(t, e, treeType, idRestoreTank, idRestoreOther, idRestoreChild, 0, 400)
		_, err := e.RemoveMatrixNode(context.Background(), writerTree, idRestoreTank, PruningHoldingTank)
		require.NoError(t, err)
	}
}

// respellIDs replaces every quoted occurrence of each user's ID in data with spell's spelling of it.
func respellIDs(t *testing.T, data json.RawMessage, users []string, spell func(string) string) json.RawMessage {
	t.Helper()
	out := []byte(data)
	replaced := 0
	for _, user := range users {
		quoted := []byte(`"` + user + `"`)
		replaced += bytes.Count(out, quoted)
		spelled, err := json.Marshal(spell(user))
		require.NoError(t, err)
		out = bytes.ReplaceAll(out, quoted, spelled)
	}
	require.Positive(t, replaced, "quoted IDs of %v in the snapshot", users)
	return out
}

// withoutField removes a top-level field from snapshot data.
func withoutField(t *testing.T, data json.RawMessage, field string) json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fields))
	require.Contains(t, fields, field, "the snapshot's top-level fields")
	delete(fields, field)
	out, err := json.Marshal(fields)
	require.NoError(t, err)
	return out
}

// restoredIdentity is the user, parent and sponsor IDs of a position.
func restoredIdentity(pos *EnginePosition) [3]string {
	identity := [3]string{pos.UserID}
	if pos.ParentUserID != nil {
		identity[1] = *pos.ParentUserID
	}
	if pos.SponsorUserID != nil {
		identity[2] = *pos.SponsorUserID
	}
	return identity
}

func TestFakeWriterEngine_RestoresEverySnapshotIDSpellingTheWorkerAccepts(t *testing.T) {
	ctx := context.Background()
	canonicalTree := testTreeUUID(3)
	users := []string{idRestoreRoot, idRestoreChild, idRestoreOther, idRestoreTank}
	spellings := []struct {
		name  string
		spell func(string) string
	}{
		{"uppercase", strings.ToUpper},
		{"braced", func(v string) string { return "{" + v + "}" }},
		{"braced uppercase", func(v string) string { return "{" + strings.ToUpper(v) + "}" }},
		{"urn", func(v string) string { return "urn:uuid:" + v }},
		{"urn uppercase", func(v string) string { return "urn:uuid:" + strings.ToUpper(v) }},
		{"simple", func(v string) string { return strings.ReplaceAll(v, "-", "") }},
	}
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
		for i, sp := range spellings {
			other := spellings[(i+1)%len(spellings)]
			t.Run(treeType+" "+sp.name, func(t *testing.T) {
				client := startWorker(t)
				fake := newFakeWriterEngine()
				for _, e := range []removalAgreementEngine{client, fake} {
					idRestoreSetup(t, e, treeType)
					taken, err := e.TakeSnapshot(ctx, writerTree)
					require.NoError(t, err)
					spelled := respellIDs(t, taken.Data, users, sp.spell)
					require.NoError(t, e.RestoreSnapshot(ctx, restoredTree, treeType, spelled), "the spelled restore")
					require.NoError(t, e.RestoreSnapshot(ctx, canonicalTree, treeType, taken.Data), "the canonical restore")
				}

				for _, user := range []string{idRestoreRoot, idRestoreChild, idRestoreOther} {
					for _, lookup := range []string{user, sp.spell(user), other.spell(user)} {
						workerPos, err := client.GetPosition(ctx, restoredTree, lookup)
						require.NoError(t, err, "the worker's lookup of %q", lookup)
						fakePos, err := fake.GetPosition(ctx, restoredTree, lookup)
						require.NoError(t, err, "the fake's lookup of %q", lookup)
						assert.Equal(t, user, workerPos.UserID, "the user the worker found for %q", lookup)
						assert.Equal(t, restoredIdentity(workerPos), restoredIdentity(fakePos), "the IDs found for %q", lookup)
					}
				}
				if treeType == treeTypeMatrix {
					for _, lookup := range []string{idRestoreTank, sp.spell(idRestoreTank)} {
						place := CheckAddNodeAt(lookup, idRestoreRoot, idRestoreRoot, 2, 900)
						workerErr := client.CheckMutation(ctx, restoredTree, place)
						require.Equal(t, "USER_IN_HOLDING_TANK", engineCodeOf(workerErr),
							"the worker's check of placing tanked user %q", lookup)
						assert.Equal(t, engineErrorOf(workerErr), engineErrorOf(fake.CheckMutation(ctx, restoredTree, place)),
							"placing tanked user %q", lookup)
					}
				}
				assert.Equal(t, fake.trees[canonicalTree], fake.trees[restoredTree],
					"the fake's tree from the spelled snapshot against the one from the canonical snapshot")
				workerSpelled, err := client.TakeSnapshot(ctx, restoredTree)
				require.NoError(t, err)
				workerCanonical, err := client.TakeSnapshot(ctx, canonicalTree)
				require.NoError(t, err)
				assert.JSONEq(t, string(workerCanonical.Data), string(workerSpelled.Data),
					"the worker's tree from the spelled snapshot against the one from the canonical snapshot")
			})
		}
	}
}

func TestFakeWriterEngine_RefusesANonUUIDSnapshotIDAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
		for _, bad := range nonUUIDSnapshotIDs {
			t.Run(treeType+" "+bad.name, func(t *testing.T) {
				client := startWorker(t)
				fake := newFakeWriterEngine()
				var errs []error
				for _, e := range []removalAgreementEngine{client, fake} {
					idRestoreSetup(t, e, treeType)
					taken, err := e.TakeSnapshot(ctx, writerTree)
					require.NoError(t, err)
					data := respellIDs(t, taken.Data, []string{idRestoreOther}, func(string) string { return bad.value })
					errs = append(errs, e.RestoreSnapshot(ctx, restoredTree, treeType, data))
				}

				requireSnapshotIDRefusalsAgree(t, treeType, errs[0], errs[1])
				requireEngineRefusal(t, errs[1], "INVALID_PARAMS",
					fmt.Sprintf("failed to deserialize %s snapshot: UUID parsing failed: %q is not a UUID", treeType, bad.value))
				assert.NotContains(t, fake.trees, restoredTree)
			})
		}
	}
}

// twoSpellingsSnapshots returns each engine's snapshot of the idRestoreSetup tree
// with idRestoreOther held a second time under its uppercase spelling.
func twoSpellingsSnapshots(t *testing.T, client, fake removalAgreementEngine, treeType string) (json.RawMessage, json.RawMessage) {
	t.Helper()
	ctx := context.Background()
	upper := strings.ToUpper(idRestoreOther)
	idRestoreSetup(t, client, treeType)
	idRestoreSetup(t, fake, treeType)
	workerTaken, err := client.TakeSnapshot(ctx, writerTree)
	require.NoError(t, err)
	fakeTaken, err := fake.TakeSnapshot(ctx, writerTree)
	require.NoError(t, err)
	workerData := editWorkerSnapshot(t, workerTaken.Data, func(a *workerArena) {
		node := a.Nodes[a.slot(t, idRestoreOther)]
		node.UserID = upper
		a.Nodes = append(a.Nodes, node)
		a.Index[upper] = len(a.Nodes) - 1
	})
	fakeData := editFakeSnapshot(t, fakeTaken.Data, func(s *fakeSnapshot) {
		s.Nodes[upper] = s.Nodes[idRestoreOther]
	})
	return workerData, fakeData
}

func TestFakeWriterEngine_RefusesASnapshotHoldingOneUserUnderTwoSpellings(t *testing.T) {
	ctx := context.Background()
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
		t.Run(treeType+" node", func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			workerData, fakeData := twoSpellingsSnapshots(t, client, fake, treeType)

			workerErr := client.RestoreSnapshot(ctx, restoredTree, treeType, workerData)
			fakeErr := fake.RestoreSnapshot(ctx, restoredTree, treeType, fakeData)

			var workerRefusal *EngineError
			require.ErrorAs(t, workerErr, &workerRefusal, "the worker's answer")
			require.Equal(t, "INCONSISTENT_SNAPSHOT", workerRefusal.Code, "the worker's code")
			require.Regexp(t, `^node slot \d+ holds `+idRestoreOther+`; the index does not map that user to this slot$`,
				workerRefusal.Message, "the worker's message")
			requireEngineRefusal(t, fakeErr, "INCONSISTENT_SNAPSHOT",
				"the snapshot holds user "+idRestoreOther+" under two spellings")
			assert.NotContains(t, fake.trees, restoredTree)
		})
		t.Run(treeType+" recruit list", func(t *testing.T) {
			fake := newFakeWriterEngine()
			idRestoreSetup(t, fake, treeType)
			taken, err := fake.TakeSnapshot(ctx, writerTree)
			require.NoError(t, err)

			err = fake.RestoreSnapshot(ctx, restoredTree, treeType, editFakeSnapshot(t, taken.Data, func(s *fakeSnapshot) {
				s.Sponsored[strings.ToUpper(idRestoreChild)] = s.Sponsored[idRestoreChild]
			}))

			requireEngineRefusal(t, err, "INCONSISTENT_SNAPSHOT",
				"the snapshot holds two recruit lists for "+idRestoreChild)
			assert.NotContains(t, fake.trees, restoredTree)
		})
	}
}

func TestFakeWriterEngine_RefusesASmallMatrixWidthBeforeAUserUnderTwoSpellings(t *testing.T) {
	ctx := context.Background()
	for _, width := range []string{"0", "1"} {
		t.Run("width "+width, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			workerData, fakeData := twoSpellingsSnapshots(t, client, fake, treeTypeMatrix)
			setWidth := func(data json.RawMessage) json.RawMessage {
				var fields map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(data, &fields))
				require.Contains(t, fields, "width", "the snapshot's top-level fields")
				fields["width"] = json.RawMessage(width)
				out, err := json.Marshal(fields)
				require.NoError(t, err)
				return out
			}

			workerErr := client.RestoreSnapshot(ctx, restoredTree, treeTypeMatrix, setWidth(workerData))
			fakeErr := fake.RestoreSnapshot(ctx, restoredTree, treeTypeMatrix, setWidth(fakeData))

			require.Equal(t, "INCONSISTENT_SNAPSHOT: the tree declares a width of "+width+"; a matrix width is at least 2",
				engineErrorOf(workerErr), "the worker's answer")
			assert.Equal(t, engineErrorOf(workerErr), engineErrorOf(fakeErr), "the fake's answer")
			assert.NotContains(t, fake.trees, restoredTree)
		})
	}
}

func TestFakeWriterEngine_RefusesADecodeFaultBeforeAUserUnderTwoSpellings(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, treeType, field, badUser string }{
		{"binary without slots", treeTypeBinary, "slots", ""},
		{"matrix without width", treeTypeMatrix, "width", ""},
		{"matrix with a non-UUID tank user", treeTypeMatrix, "", idRestoreTank},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			workerData, fakeData := twoSpellingsSnapshots(t, client, fake, tc.treeType)
			edit := func(data json.RawMessage) json.RawMessage {
				if tc.field != "" {
					return withoutField(t, data, tc.field)
				}
				return respellIDs(t, data, []string{tc.badUser}, func(string) string { return "not-a-uuid" })
			}

			workerErr := client.RestoreSnapshot(ctx, restoredTree, tc.treeType, edit(workerData))
			fakeErr := fake.RestoreSnapshot(ctx, restoredTree, tc.treeType, edit(fakeData))

			if tc.field == "" {
				requireSnapshotIDRefusalsAgree(t, tc.treeType, workerErr, fakeErr)
			} else {
				var workerRefusal *EngineError
				require.ErrorAs(t, workerErr, &workerRefusal, "the worker's answer")
				require.Regexp(t, `^failed to deserialize `+tc.treeType+" snapshot: missing field `"+tc.field+"`"+
					snapshotPositionNote, workerRefusal.Message, "the worker's message")
				requireRefusalsAgree(t, workerErr, fakeErr)
			}
			assert.NotContains(t, fake.trees, restoredTree)
		})
	}
}

func TestFakeWriterEngine_RefusesABadSnapshotIDBeforeAMissingField(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ treeType, field string }{
		{treeTypeBinary, "slots"},
		{treeTypeMatrix, "width"},
	} {
		for _, badID := range []bool{true, false} {
			name := tc.treeType + " without " + tc.field
			if badID {
				name += " and with a bad ID"
			}
			t.Run(name, func(t *testing.T) {
				client := startWorker(t)
				fake := newFakeWriterEngine()
				var errs []error
				for _, e := range []removalAgreementEngine{client, fake} {
					idRestoreSetup(t, e, tc.treeType)
					taken, err := e.TakeSnapshot(ctx, writerTree)
					require.NoError(t, err)
					data := withoutField(t, taken.Data, tc.field)
					if badID {
						data = respellIDs(t, data, []string{idRestoreOther}, func(string) string { return "not-a-uuid" })
					}
					errs = append(errs, e.RestoreSnapshot(ctx, restoredTree, tc.treeType, data))
				}

				if badID {
					requireSnapshotIDRefusalsAgree(t, tc.treeType, errs[0], errs[1])
				} else {
					var workerRefusal *EngineError
					require.ErrorAs(t, errs[0], &workerRefusal, "the worker's answer")
					require.Regexp(t, `^failed to deserialize `+tc.treeType+" snapshot: missing field `"+tc.field+"`"+
						snapshotPositionNote, workerRefusal.Message, "the worker's message")
					requireRefusalsAgree(t, errs[0], errs[1])
				}
				assert.NotContains(t, fake.trees, restoredTree)
			})
		}
	}
}
