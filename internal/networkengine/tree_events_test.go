package networkengine

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRootAddedPayload_RecordsTheTreeShape(t *testing.T) {
	width, spillover := 3, "breadth_first"
	at := time.Unix(0, 0).UTC()

	matrix, err := json.Marshal(RootAddedPayload{
		TreeID: "t", UserID: "u", SponsorID: "u", EnrolledAt: at,
		TreeType: "matrix", MatrixWidth: &width, MatrixSpillover: &spillover,
	})
	require.NoError(t, err)
	assert.JSONEq(t, `{"tree_id":"t","user_id":"u","sponsor_id":"u","enrolled_at":"1970-01-01T00:00:00Z",
		"tree_type":"matrix","matrix_width":3,"matrix_spillover":"breadth_first"}`, string(matrix))

	unilevel, err := json.Marshal(RootAddedPayload{
		TreeID: "t", UserID: "u", SponsorID: "u", EnrolledAt: at, TreeType: "unilevel",
	})
	require.NoError(t, err)
	assert.JSONEq(t, `{"tree_id":"t","user_id":"u","sponsor_id":"u","enrolled_at":"1970-01-01T00:00:00Z",
		"tree_type":"unilevel"}`, string(unilevel))
}

func TestCheckNodePlacedShape(t *testing.T) {
	pos := func(n int) *int { return &n }
	cases := []struct {
		name     string
		treeType string
		position *int
		want     string
	}{
		{"unilevel without a position", "unilevel", nil, ""},
		{"binary left", "binary", pos(0), ""},
		{"binary right", "binary", pos(1), ""},
		{"matrix at the ceiling", "matrix", pos(255), ""},
		{"unsupported type", "streamline", nil,
			`node_placed for u in tree t has unsupported tree_type "streamline"`},
		{"negative position", "binary", pos(-1),
			"node_placed for u in tree t has negative position -1"},
		{"matrix without a position", "matrix", nil,
			"matrix node_placed for u in tree t has no position; matrix events must carry explicit placement"},
		{"matrix above the ceiling", "matrix", pos(256),
			"matrix node_placed for u in tree t has position 256 above the 255 slot ceiling"},
		{"binary without a position", "binary", nil,
			"binary node_placed for u in tree t needs position 0 or 1"},
		{"binary past the right slot", "binary", pos(2),
			"binary node_placed for u in tree t needs position 0 or 1"},
		{"unilevel with a position", "unilevel", pos(0),
			"unilevel node_placed for u in tree t carries position 0; unilevel trees have no slots"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkNodePlacedShape(NodePlacedPayload{
				TreeID: "t", UserID: "u", TreeType: tc.treeType, Position: tc.position,
			})
			if tc.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, tc.want)
		})
	}
}

func TestCheckNodePlacedOnStream_AcceptsOnlyTheStreamsTreeType(t *testing.T) {
	positions := map[string]*int{treeTypeUnilevel: nil, treeTypeBinary: intPtr(0), treeTypeMatrix: intPtr(0)}
	types := []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix}
	for _, stream := range types {
		for _, label := range types {
			t.Run(label+" on a "+stream+" stream", func(t *testing.T) {
				p := NodePlacedPayload{TreeID: writerTree, UserID: writerChild, ParentID: writerRoot,
					SponsorID: writerRoot, Position: positions[label], TreeType: label, EnrolledAt: writeTime}

				err := checkNodePlacedOnStream(p, stream)

				if label == stream {
					assert.NoError(t, err)
					return
				}
				assert.EqualError(t, err, "node_placed for "+writerChild+" in tree "+writerTree+
					` has tree_type "`+label+`", and the stream records tree type `+stream)
			})
		}
	}
}

func TestCheckCanonicalID(t *testing.T) {
	refused := func(v string) string {
		return fmt.Sprintf("root_added in tree t has user_id %q, which is not a canonical UUID", v)
	}
	cases := []struct {
		name     string
		value    string
		allowNil bool
		want     string
	}{
		{"a canonical UUID", testUserUUID(1), false, ""},
		{"the nil UUID where nil is allowed", uuid.Nil.String(), true, ""},
		{"the nil UUID where nil is refused", uuid.Nil.String(), false, "root_added in tree t has the nil UUID as user_id"},
		{"an empty value", "", false, refused("")},
		{"an empty value where nil is allowed", "", true, refused("")},
		{"a blank value", " ", false, refused(" ")},
		{"a value that is not a UUID", "nope", false, refused("nope")},
		{"an uppercase UUID", "AAAAAAAA-AAAA-AAAA-AAAA-000000000001", false, refused("AAAAAAAA-AAAA-AAAA-AAAA-000000000001")},
		{"a braced UUID", "{" + testUserUUID(1) + "}", false, refused("{" + testUserUUID(1) + "}")},
		{"a urn UUID", "urn:uuid:" + testUserUUID(1), false, refused("urn:uuid:" + testUserUUID(1))},
		{"a UUID with no hyphens", "00000000000000000000000000000001", false, refused("00000000000000000000000000000001")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := checkCanonicalID("root_added", "t", "user_id", c.value, c.allowNil)

			if c.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, c.want)
		})
	}
}

func TestCheckEventIDs(t *testing.T) {
	ok, nilID := testUserUUID(1), uuid.Nil.String()
	root := func(user, sponsor string) func() error {
		return func() error {
			return checkRootAddedIDs(RootAddedPayload{TreeID: "t", UserID: user, SponsorID: sponsor})
		}
	}
	placed := func(user, parent, sponsor string) func() error {
		return func() error {
			return checkNodePlacedIDs(NodePlacedPayload{TreeID: "t", UserID: user, ParentID: parent, SponsorID: sponsor})
		}
	}
	cases := []struct {
		name  string
		check func() error
		want  string
	}{
		{"a root_added with canonical IDs", root(ok, ok), ""},
		{"a root_added whose sponsor is the nil UUID", root(ok, nilID), ""},
		{"a root_added whose user is the nil UUID", root(nilID, ok), "root_added in tree t has the nil UUID as user_id"},
		{"a root_added whose sponsor is empty", root(ok, ""), `root_added in tree t has sponsor_id "", which is not a canonical UUID`},
		{"a node_placed with canonical IDs", placed(ok, ok, ok), ""},
		{"a node_placed whose user is not a UUID", placed("nope", ok, ok), `node_placed in tree t has user_id "nope", which is not a canonical UUID`},
		{"a node_placed whose parent is the nil UUID", placed(ok, nilID, ok), "node_placed in tree t has the nil UUID as parent_id"},
		{"a node_placed whose sponsor is the nil UUID", placed(ok, ok, nilID), "node_placed in tree t has the nil UUID as sponsor_id"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.check()

			if c.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, c.want)
		})
	}
}
