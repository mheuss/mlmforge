package main

import (
	"encoding/json"
	"testing"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/require"
)

func TestTreeLoad_ReportsAnInvalidStoredRoot(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	tree, other, root := testTreeID(1218), testTreeID(1219), testUserID(1)
	stream := networkengine.TreeStreamName(tree)
	in := "root_added at version 1 in stream " + stream
	width, narrow, wide := 2, 1, 256
	decodeErr := json.Unmarshal([]byte(`[1]`), &networkengine.RootAddedPayload{})
	require.Error(t, decodeErr)
	spillover, deep := "breadth_first", "depth_first"
	rootOf := func(treeType string) networkengine.RootAddedPayload {
		return networkengine.RootAddedPayload{TreeID: tree, UserID: root, SponsorID: root,
			EnrolledAt: rejectTime, TreeType: treeType}
	}
	matrix := func(w *int, s *string) networkengine.RootAddedPayload {
		p := rootOf("matrix")
		p.MatrixWidth, p.MatrixSpillover = w, s
		return p
	}
	withWidth := rootOf("unilevel")
	withWidth.MatrixWidth = &width
	ofOther := rootOf("unilevel")
	ofOther.TreeID = other
	cases := []struct {
		name      string
		eventType string
		payload   any
		loadType  string
		want      string
	}{
		{"another event type", networkengine.EventTypeNodePlaced,
			networkengine.NodePlacedPayload{TreeID: tree, UserID: testUserID(2), ParentID: root, SponsorID: root,
				TreeType: "unilevel", EnrolledAt: rejectTime},
			"unilevel", "stream " + stream + ` holds "tree.node_placed" at version 1, not tree.root_added`},
		{"a payload that does not decode", networkengine.EventTypeRootAdded, json.RawMessage(`[1]`),
			"unilevel", "unmarshal " + in + ": " + decodeErr.Error()},
		{"another tree's root", networkengine.EventTypeRootAdded, ofOther,
			"unilevel", in + ` names tree "` + other + `"`},
		{"no tree_type", networkengine.EventTypeRootAdded, rootOf(""),
			"unilevel", in + " has no tree_type"},
		{"an unsupported tree_type", networkengine.EventTypeRootAdded, rootOf("streamline"),
			"unilevel", in + ` has unsupported tree_type "streamline"`},
		{"a unilevel root with a matrix width", networkengine.EventTypeRootAdded, withWidth,
			"unilevel", "unilevel " + in + " carries a matrix width or spillover, which only a matrix root carries"},
		{"a matrix root with no width", networkengine.EventTypeRootAdded, matrix(nil, &spillover),
			"matrix", "matrix " + in + " has no matrix_width"},
		{"a matrix root with no spillover", networkengine.EventTypeRootAdded, matrix(&width, nil),
			"matrix", "matrix " + in + " has no matrix_spillover"},
		{"a width below the range keeps the stored-root label and prefix", networkengine.EventTypeRootAdded,
			matrix(&narrow, &spillover),
			"matrix", in + ": tree " + tree + " has matrix width 1 outside the supported range 2..255"},
		{"a width above the range", networkengine.EventTypeRootAdded, matrix(&wide, &spillover),
			"matrix", in + ": tree " + tree + " has matrix width 256 outside the supported range 2..255"},
		{"an unsupported spillover", networkengine.EventTypeRootAdded, matrix(&width, &deep),
			"matrix", in + ": tree " + tree + ` has unsupported spillover "depth_first"`},
	}
	header := "Error: load refused before any engine call (stored_root_invalid); the engine is unchanged: "
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pool := pgContainer.NewPool(t)
			appendUnprojected(t, platform.NewPostgresEventStore(pool), tree, 0, tc.eventType, tc.payload)

			out, err := runTreeCmd(t, "load", "--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree,
				"--tree-type", tc.loadType)

			require.Equal(t, 1, exitCode(err), "stdout: %s stderr: %s", out.stdout.String(), out.stderr.String())
			var rejected *networkengine.TreeLoadRejectedError
			require.ErrorAs(t, err, &rejected)
			require.Equal(t, networkengine.TreeLoadStoredRootInvalid, rejected.Kind)
			require.Empty(t, out.stdout.String())
			stderr := out.stderr.String()
			require.Equal(t, header+tc.want+"\n", stderr)
		})
	}
}
