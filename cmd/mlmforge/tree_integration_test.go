package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/require"
)

// workerRelPath is the compiled Rust worker, relative to this package.
const workerRelPath = "../../engine/target/debug/network-engine-worker"

// requireWorker returns the worker path, or skips unless CI is set.
//
// A silent skip in CI would report green having started no worker.
func requireWorker(t *testing.T) string {
	t.Helper()
	path := os.Getenv(workerPathEnv)
	if path == "" {
		path = workerRelPath
	}
	abs, err := filepath.Abs(path)
	require.NoError(t, err)
	info, err := os.Stat(abs)
	if err != nil {
		// A permission or I/O error is not an absent binary, and skipping on
		// one is indistinguishable from a pass.
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("stat worker binary at %s: %v", abs, err)
		}
		if ci := os.Getenv("CI"); ci != "" {
			t.Fatalf("stat worker binary at %s: %v (CI=%q); build it with 'cargo build --workspace' in engine/", abs, err, ci)
		}
		t.Skipf("stat worker binary at %s: %v", abs, err)
	}
	requireWorkerNotStale(t, abs, info.ModTime())
	return abs
}

// requireWorkerNotStale fails when a Rust source is newer than the binary.
//
// Without this check, a focused run of these cases can exercise a worker built
// before the last change to the engine.
func requireWorkerNotStale(t *testing.T, binPath string, built time.Time) {
	t.Helper()
	root, err := filepath.Abs("../../engine")
	require.NoError(t, err)

	generated := filepath.Join(root, "target")

	var newer string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// Matching on the directory name alone would also skip a tests
		// directory under src/, whose files do reach the worker.
		if d.IsDir() {
			if path == generated || isCrateIntegrationTests(path) {
				return fs.SkipDir
			}
			return nil
		}
		if !isWorkerInput(path) {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		if info.ModTime().After(built) {
			newer = path
		}
		return nil
	})
	require.NoError(t, err)
	if newer != "" {
		t.Fatalf("worker at %s is older than %s; rebuild with 'cargo build --workspace' in engine/ (do not touch the binary)", binPath, newer)
	}
}

// isWorkerInput reports whether a change to path can change the worker binary.
func isWorkerInput(path string) bool {
	// Narrowing this to .rs makes the check green over a dependency bump.
	switch filepath.Base(path) {
	case "Cargo.toml", "Cargo.lock":
		return true
	}
	return filepath.Ext(path) == ".rs"
}

// isCrateIntegrationTests reports whether path is a "tests" directory sitting
// beside a Cargo.toml. Those files compile into their own binaries, so the
// worker can never be stale against them.
func isCrateIntegrationTests(path string) bool {
	if filepath.Base(path) != "tests" {
		return false
	}
	_, err := os.Stat(filepath.Join(filepath.Dir(path), "Cargo.toml"))
	return err == nil
}

// testTreeID and testUserID build deterministic UUIDs for test rows.
func testTreeID(n int) string { return fmt.Sprintf("aaaaaaaa-aaaa-aaaa-aaaa-%012d", n) }
func testUserID(n int) string { return fmt.Sprintf("00000000-0000-0000-0000-%012d", n) }

// cmdOutput keeps the two streams apart. One buffer cannot tell a message
// written to stdout from the same message written to stderr.
type cmdOutput struct {
	stdout bytes.Buffer
	stderr bytes.Buffer
}

const (
	testAdmin  = "0000000a-0000-0000-0000-000000000001"
	testReason = "command test"
)

// asAdmin returns args with each of --admin-id and --reason that its tree
// subcommand takes and args leaves out.
func asAdmin(args []string) []string {
	cmd, _, err := newTreeCmd().Find(args[:1])
	if err != nil {
		return args
	}
	out := slices.Clone(args)
	for _, f := range [][2]string{{"admin-id", testAdmin}, {"reason", testReason}} {
		if cmd.Flags().Lookup(f[0]) != nil && !slices.Contains(args, "--"+f[0]) {
			out = append(out, "--"+f[0], f[1])
		}
	}
	return out
}

// runTreeCmd executes one tree subcommand as testAdmin.
func runTreeCmd(t *testing.T, args ...string) (*cmdOutput, error) {
	t.Helper()
	return runTreeCmdAsTyped(t, asAdmin(args)...)
}

// runTreeCmdAsTyped executes one tree subcommand with only the flags args names.
func runTreeCmdAsTyped(t *testing.T, args ...string) (*cmdOutput, error) {
	t.Helper()
	cmd := newTreeCmd()
	out := &cmdOutput{}
	cmd.SetOut(&out.stdout)
	cmd.SetErr(&out.stderr)
	cmd.SetArgs(args)
	return out, cmd.Execute()
}

// seedTree adds a unilevel root and n children under it through the commands.
func seedTree(t *testing.T, worker, treeID string, children int) {
	t.Helper()
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", treeID}
	root := testUserID(1)
	out, err := runTreeCmd(t, append([]string{"add-root", "--user-id", root, "--sponsor-id", root,
		"--tree-type", "unilevel", "--enrolled-at", "2026-09-23T12:00:00Z"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	for i := range children {
		out, err := runTreeCmd(t, append([]string{"place", "--user-id", testUserID(i + 2), "--parent-id", root,
			"--sponsor-id", root, "--enrolled-at", "2026-09-23T13:00:00Z"}, conn...)...)
		require.NoError(t, err, out.stderr.String())
	}
}

// The node count is what separates this from an empty tree.
func TestTreeLoad_SucceedsForAWellFormedTree(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	_ = pgContainer.NewPool(t)
	tree := testTreeID(1)
	seedTree(t, worker, tree, 2)

	out, err := runTreeCmd(t,
		"load",
		"--db-url", pgContainer.DSN,
		"--worker", worker,
		"--tree-id", tree,
		"--tree-type", "unilevel",
	)

	require.NoError(t, err)
	// The count is what makes a replayed tree distinguishable from an empty
	// one at a terminal. Root plus two children.
	require.Equal(t, "loaded tree "+tree+" (3 nodes)\n", out.stdout.String())
	require.Empty(t, out.stderr.String())
}

func TestTreeLoad_PrintsTheCanonicalTreeID(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	_ = pgContainer.NewPool(t)
	tree := testTreeID(5)
	seedTree(t, worker, tree, 1)

	out, err := runTreeCmd(t,
		"load",
		"--db-url", pgContainer.DSN,
		"--worker", worker,
		"--tree-id", strings.ToUpper(tree),
		"--tree-type", "unilevel",
	)

	require.NoError(t, err)
	require.Equal(t, "loaded tree "+tree+" (2 nodes)\n", out.stdout.String())
	require.Empty(t, out.stderr.String())
}

// The rows have to leave Postgres and reach the load. A tree holding only a
// child and no depth-0 root is rejected by name.
func TestTreeLoad_ReadsTheStoredRows(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree := testTreeID(4)

	orphan, absent := testUserID(11), testUserID(12)
	// One active row for the orphan, with no projection row beside it.
	_, err := pool.Exec(t.Context(), `INSERT INTO tree_nodes
		(id, tree_id, user_id, parent_id, sponsor_id, position, depth, enrolled_at,
		 created_at, updated_at, removed_at, removed_by_event_id, placed_version)
		VALUES ($1, $2, $3, $4, $5, NULL, 1, $6, now(), now(), NULL, NULL, 1)`,
		testTreeID(110), tree, orphan, absent, absent, time.Unix(1, 0).UTC())
	require.NoError(t, err)

	out, err := runTreeCmd(t,
		"load",
		"--db-url", pgContainer.DSN,
		"--worker", worker,
		"--tree-id", tree,
		"--tree-type", "unilevel",
	)

	require.Error(t, err)
	// The kind is the discriminating part, not the shared "engine is unchanged"
	// text.
	require.Contains(t, out.stderr.String(), "data_invalid")
	require.Empty(t, out.stdout.String())
}

// An empty tree is not an error. The command has to report that as success
// rather than inventing a failure.
func TestTreeLoad_AnEmptyTreeIsNotAFailure(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	_ = pgContainer.NewPool(t)

	tree := testTreeID(2)
	out, err := runTreeCmd(t,
		"load",
		"--db-url", pgContainer.DSN,
		"--worker", worker,
		"--tree-id", tree,
		"--tree-type", "unilevel",
	)

	require.NoError(t, err)
	// It must not say it loaded one. A typo'd tree ID reads the same zero rows
	// as a genuinely empty tree, and nothing else distinguishes them.
	require.Equal(t, "tree "+tree+" holds no rows; nothing was loaded\n", out.stdout.String())
	require.NotContains(t, out.stdout.String(), "loaded tree")
}

// An unsupported tree type is refused, the message reaches stderr, and cobra
// appends no usage.
func TestTreeLoad_ReportsAConfigRejection(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	_ = pgContainer.NewPool(t)

	out, err := runTreeCmd(t,
		"load",
		"--db-url", pgContainer.DSN,
		"--worker", worker,
		"--tree-id", testTreeID(3),
		"--tree-type", "streamline",
	)

	require.Error(t, err)
	require.Contains(t, out.stderr.String(), "config_invalid")
	require.Empty(t, out.stdout.String())
	require.NotContains(t, out.stderr.String(), "Usage:")
}

// eventIDPattern matches an event ID in command output.
const eventIDPattern = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

// appendedEventID returns the event ID from a command's "appended event" line.
func appendedEventID(t *testing.T, stdout string) string {
	t.Helper()
	m := regexp.MustCompile(`appended event (` + eventIDPattern + `) at version`).FindStringSubmatch(stdout)
	require.Len(t, m, 2, "stdout: %q", stdout)
	return m[1]
}

func TestTreeWrite_AddRootPlaceRemoveThenLoad(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	_ = pgContainer.NewPool(t)
	tree, root, child := testTreeID(30), testUserID(1), testUserID(2)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	stream := "tree-" + tree

	out, err := runTreeCmd(t, append([]string{"add-root", "--user-id", root, "--sponsor-id", root,
		"--tree-type", "unilevel", "--enrolled-at", "2026-09-23T12:00:00Z"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	require.Regexp(t, `^appended event `+eventIDPattern+` at version 1 to stream `+stream+`; projected\n$`, out.stdout.String())
	require.Empty(t, out.stderr.String())

	out, err = runTreeCmd(t, append([]string{"place", "--user-id", child, "--parent-id", root,
		"--sponsor-id", root, "--enrolled-at", "2026-09-23T13:00:00Z"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	require.Regexp(t, `^appended event `+eventIDPattern+
		` at version 2 to stream `+stream+`; projected\nparent: `+root+`\n$`, out.stdout.String())
	require.Empty(t, out.stderr.String())

	out, err = runTreeCmd(t, append([]string{"load", "--tree-type", "unilevel"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	require.Equal(t, "loaded tree "+tree+" (2 nodes)\n", out.stdout.String())

	out, err = runTreeCmd(t, append([]string{"remove", "--user-id", child}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	require.Regexp(t, `^appended event `+eventIDPattern+
		` at version 3 to stream `+stream+`; projected\n$`, out.stdout.String())
	require.Empty(t, out.stderr.String())

	out, err = runTreeCmd(t, append([]string{"load", "--tree-type", "unilevel"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	require.Equal(t, "loaded tree "+tree+" (1 nodes)\n", out.stdout.String())
}

func TestTreeWrite_ARefusedPlacementExitsNonZeroAndAppendsNothing(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree, root := testTreeID(31), testUserID(1)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	out, err := runTreeCmd(t, append([]string{"add-root", "--user-id", root, "--sponsor-id", root,
		"--tree-type", "unilevel"}, conn...)...)
	require.NoError(t, err, out.stderr.String())

	out, err = runTreeCmd(t, append([]string{"place", "--user-id", root, "--parent-id", root,
		"--sponsor-id", root}, conn...)...)

	require.Error(t, err)
	require.Empty(t, out.stdout.String())
	require.Contains(t, out.stderr.String(), "check_change in tree "+tree+" returned: ")
	require.Contains(t, out.stderr.String(), "USER_ALREADY_EXISTS")
	require.Contains(t, out.stderr.String(), "nothing was appended")
	stored, err := platform.NewPostgresEventStore(pool).ReadStream(t.Context(), "tree-"+tree, 1, 0)
	require.NoError(t, err)
	require.Len(t, stored, 1)
}

func TestTreeRemove_AMatrixTreeDefaultsToAttachAndTakesANamedMode(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree, root, child := testTreeID(582), testUserID(1), testUserID(2)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	out, err := runTreeCmd(t, append([]string{"add-root", "--user-id", root, "--sponsor-id", root,
		"--tree-type", "matrix", "--matrix-width", "2", "--matrix-spillover", "breadth_first"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	out, err = runTreeCmd(t, append([]string{"place", "--user-id", child, "--parent-id", root,
		"--sponsor-id", root, "--position", "0"}, conn...)...)
	require.NoError(t, err, out.stderr.String())

	out, err = runTreeCmd(t, append([]string{"remove", "--user-id", child}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	require.Contains(t, out.stdout.String(), "at version 3 to stream tree-"+tree+"; projected")
	stored, err := platform.NewPostgresEventStore(pool).ReadStream(t.Context(), "tree-"+tree, 1, 0)
	require.NoError(t, err)
	require.Len(t, stored, 3)
	var removal networkengine.NodesChangedPayload
	require.NoError(t, json.Unmarshal(stored[2].Payload, &removal))
	require.Equal(t, networkengine.RemovalAttach, removal.Reason.Mode)

	out, err = runTreeCmd(t, append([]string{"place", "--user-id", child, "--parent-id", root,
		"--sponsor-id", root, "--position", "0"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	out, err = runTreeCmd(t, append([]string{"remove", "--user-id", child, "--pruning-mode", "holding_tank"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	require.Contains(t, out.stdout.String(), "at version 5 to stream tree-"+tree+"; projected")
	stored, err = platform.NewPostgresEventStore(pool).ReadStream(t.Context(), "tree-"+tree, 1, 0)
	require.NoError(t, err)
	require.Len(t, stored, 5)
	var tanked networkengine.NodesChangedPayload
	require.NoError(t, json.Unmarshal(stored[4].Payload, &tanked))
	require.Equal(t, networkengine.RemovalHoldingTank, tanked.Reason.Mode)
}

func TestTreeRemove_AUnilevelTreeRefusesAPruningMode(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree := testTreeID(583)
	seedTree(t, worker, tree, 1)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}

	out, err := runTreeCmd(t, append([]string{"remove", "--user-id", testUserID(2), "--pruning-mode", "promote_earliest"}, conn...)...)

	require.Error(t, err)
	require.Equal(t, 1, exitCode(err))
	require.Contains(t, out.stderr.String(), `records tree type unilevel at version 1, and the request names pruning mode "promote_earliest", which is not attach`)
	stored, err := platform.NewPostgresEventStore(pool).ReadStream(t.Context(), "tree-"+tree, 1, 0)
	require.NoError(t, err)
	require.Len(t, stored, 2)
}

func TestTreePlace_ASpilloverPlacementPrintsTheParentAndSlotItTook(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	_ = pgContainer.NewPool(t)
	tree, root, first := testTreeID(1283), testUserID(1), testUserID(2)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	out, err := runTreeCmd(t, append([]string{"add-root", "--user-id", root, "--sponsor-id", root,
		"--tree-type", "matrix", "--matrix-width", "2", "--matrix-spillover", "breadth_first"}, conn...)...)
	require.NoError(t, err, out.stderr.String())

	for i, want := range []struct{ parent, slot string }{{root, "0"}, {root, "1"}, {first, "0"}} {
		out, err = runTreeCmd(t, append([]string{"place", "--user-id", testUserID(2 + i), "--sponsor-id", root}, conn...)...)

		require.NoError(t, err, out.stderr.String())
		require.Regexp(t, `^appended event `+eventIDPattern+` at version `+fmt.Sprint(2+i)+` to stream tree-`+tree+
			`; projected\nparent: `+want.parent+`\nslot: `+want.slot+`\n$`, out.stdout.String())
		require.Empty(t, out.stderr.String())
	}
}

func TestTreePlaceFromTank_PlacesATankedUserBackOnceThenLoads(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree, root, child := testTreeID(1242), testUserID(1), testUserID(2)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	stream := "tree-" + tree
	out, err := runTreeCmd(t, append([]string{"add-root", "--user-id", root, "--sponsor-id", root,
		"--tree-type", "matrix", "--matrix-width", "2", "--matrix-spillover", "breadth_first"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	out, err = runTreeCmd(t, append([]string{"place", "--user-id", child, "--parent-id", root,
		"--sponsor-id", root, "--position", "1"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	out, err = runTreeCmd(t, append([]string{"remove", "--user-id", child, "--pruning-mode", "holding_tank"}, conn...)...)
	require.NoError(t, err, out.stderr.String())

	out, err = runTreeCmd(t, append([]string{"place-from-tank", "--user-id", child}, conn...)...)

	require.NoError(t, err, out.stderr.String())
	require.Regexp(t, `^appended event `+eventIDPattern+` at version 4 to stream `+stream+`; projected\nparent: `+root+`\nslot: 0\n$`, out.stdout.String())
	require.Empty(t, out.stderr.String())

	out, err = runTreeCmd(t, append([]string{"place-from-tank", "--user-id", child}, conn...)...)

	require.Error(t, err)
	require.Equal(t, 1, exitCode(err))
	require.Empty(t, out.stdout.String())
	require.Contains(t, out.stderr.String(), "USER_NOT_IN_HOLDING_TANK")
	require.Contains(t, out.stderr.String(), "nothing was appended")
	stored, err := platform.NewPostgresEventStore(pool).ReadStream(t.Context(), stream, 1, 0)
	require.NoError(t, err)
	require.Len(t, stored, 4)
	row, err := networkengine.NewPostgresTreeStore(pool).GetNode(t.Context(), tree, child)
	require.NoError(t, err)
	require.NotNil(t, row, "active row of %s", child)
	require.Equal(t, []any{root, 0, root}, []any{*row.ParentID, *row.Position, *row.SponsorID},
		"parent, slot and sponsor of %s", child)

	out, err = runTreeCmd(t, append([]string{"load", "--tree-type", "matrix"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	require.Equal(t, "loaded tree "+tree+" (2 nodes)\n", out.stdout.String())
}

func TestTreePlaceFromTank_AWaitingSponsorIsSkippedOnlyWhenAsked(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	root, grand, sponsor, person := testUserID(1), testUserID(2), testUserID(3), testUserID(4)
	for i, tc := range []struct {
		name        string
		setup       [][]string
		args        []string
		wantRefusal string
		wantSponsor string
	}{
		{
			name: "the direct sponsor is waiting",
			wantRefusal: "[SPONSOR_IN_HOLDING_TANK]: the recorded sponsor of user " + person + " is " + sponsor +
				", who has an active holding-tank entry, and the request does not skip a waiting sponsor; nothing was appended",
		},
		{
			name: "the direct sponsor is waiting and the request names a slot",
			args: []string{"--parent-id", root, "--position", "1"},
			wantRefusal: "[SPONSOR_IN_HOLDING_TANK]: the recorded sponsor of user " + person + " is " + sponsor +
				", who has an active holding-tank entry, and the request does not skip a waiting sponsor; nothing was appended",
		},
		{
			name:  "the direct sponsor has left and the next one up is waiting",
			setup: [][]string{{"drop-from-tank", "--user-id", sponsor}},
			wantRefusal: "[SPONSOR_IN_HOLDING_TANK]: the climb up the recorded sponsors started at user " + person + ", passed " + sponsor +
				" (not in the tree), and reached sponsor " + grand +
				", who has an active holding-tank entry, and the request does not skip a waiting sponsor; nothing was appended",
		},
		{
			name:        "two sponsors in a row are waiting and the option is set",
			args:        []string{"--skip-waiting-sponsor"},
			wantSponsor: root,
		},
		{
			name:        "the direct sponsor has left, the next one up is waiting and the option is set",
			setup:       [][]string{{"drop-from-tank", "--user-id", sponsor}},
			args:        []string{"--skip-waiting-sponsor"},
			wantSponsor: root,
		},
		{
			name: "the sponsor has left and nobody up the line is waiting",
			setup: [][]string{
				{"place-from-tank", "--user-id", grand},
				{"drop-from-tank", "--user-id", sponsor},
			},
			wantSponsor: grand,
		},
		{
			name: "the sponsor was placed first",
			setup: [][]string{
				{"place-from-tank", "--user-id", grand},
				{"place-from-tank", "--user-id", sponsor},
			},
			wantSponsor: sponsor,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := pgContainer.NewPool(t)
			tree := testTreeID(131001 + i)
			conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
			for _, args := range slices.Concat([][]string{
				{"add-root", "--user-id", root, "--sponsor-id", root,
					"--tree-type", "matrix", "--matrix-width", "2", "--matrix-spillover", "breadth_first"},
				{"place", "--user-id", grand, "--parent-id", root, "--sponsor-id", root, "--position", "0"},
				{"place", "--user-id", sponsor, "--parent-id", grand, "--sponsor-id", grand, "--position", "0"},
				{"place", "--user-id", person, "--parent-id", sponsor, "--sponsor-id", sponsor, "--position", "0"},
				{"remove", "--user-id", grand, "--pruning-mode", "holding_tank"},
			}, tc.setup) {
				out, err := runTreeCmd(t, slices.Concat(args, conn)...)
				require.NoError(t, err, "%s: %s", args[0], out.stderr.String())
			}
			store, events := networkengine.NewPostgresTreeStore(pool), platform.NewPostgresEventStore(pool)
			rowsBefore, err := store.GetByTree(t.Context(), tree)
			require.NoError(t, err)
			eventsBefore, err := events.ReadStream(t.Context(), "tree-"+tree, 1, 0)
			require.NoError(t, err)

			out, err := runTreeCmd(t, slices.Concat([]string{"place-from-tank", "--user-id", person}, tc.args, conn)...)

			held, heldErr := store.InHoldingTank(t.Context(), tree, person)
			require.NoError(t, heldErr)
			if tc.wantRefusal != "" {
				require.Error(t, err)
				require.Equal(t, 1, exitCode(err))
				require.Empty(t, out.stdout.String())
				require.Contains(t, out.stderr.String(), tc.wantRefusal)
				require.True(t, held, "active holding-tank entry of %s", person)
				rows, err := store.GetByTree(t.Context(), tree)
				require.NoError(t, err)
				require.Equal(t, rowsBefore, rows, "active rows")
				stored, err := events.ReadStream(t.Context(), "tree-"+tree, 1, 0)
				require.NoError(t, err)
				require.Equal(t, eventsBefore, stored, "stream events")
				return
			}
			require.NoError(t, err, out.stderr.String())
			require.Empty(t, out.stderr.String())
			require.False(t, held, "active holding-tank entry of %s", person)
			row, err := store.GetNode(t.Context(), tree, person)
			require.NoError(t, err)
			require.NotNil(t, row, "active row of %s", person)
			require.Equal(t, []any{tc.wantSponsor, tc.wantSponsor, 0}, []any{*row.SponsorID, *row.ParentID, *row.Position},
				"sponsor, parent and slot of %s", person)
		})
	}
}

func TestTreeDropFromTank_DropsATankedUserOnceThenLoads(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree, root, child := testTreeID(1007), testUserID(1), testUserID(2)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	stream := "tree-" + tree
	out, err := runTreeCmd(t, append([]string{"add-root", "--user-id", root, "--sponsor-id", root,
		"--tree-type", "matrix", "--matrix-width", "2", "--matrix-spillover", "breadth_first"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	out, err = runTreeCmd(t, append([]string{"place", "--user-id", child, "--parent-id", root,
		"--sponsor-id", root, "--position", "1"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	out, err = runTreeCmd(t, append([]string{"remove", "--user-id", child, "--pruning-mode", "holding_tank"}, conn...)...)
	require.NoError(t, err, out.stderr.String())

	before := time.Now().UTC()
	out, err = runTreeCmd(t, append([]string{"drop-from-tank", "--user-id", child}, conn...)...)
	after := time.Now().UTC()

	require.NoError(t, err, out.stderr.String())
	require.Regexp(t, `^appended event `+eventIDPattern+` at version 4 to stream `+stream+`; projected\n$`, out.stdout.String())
	require.Empty(t, out.stderr.String())
	held, err := networkengine.NewPostgresTreeStore(pool).InHoldingTank(t.Context(), tree, child)
	require.NoError(t, err)
	require.False(t, held, "active holding-tank entry of %s", child)

	out, err = runTreeCmd(t, append([]string{"drop-from-tank", "--user-id", child}, conn...)...)

	require.Error(t, err)
	require.Equal(t, 1, exitCode(err))
	require.Empty(t, out.stdout.String())
	require.Contains(t, out.stderr.String(), "USER_NOT_IN_HOLDING_TANK")
	require.Contains(t, out.stderr.String(), "nothing was appended")
	stored, err := platform.NewPostgresEventStore(pool).ReadStream(t.Context(), stream, 1, 0)
	require.NoError(t, err)
	require.Len(t, stored, 4)
	require.Equal(t, networkengine.EventTypeTankEntryDropped, stored[3].Type)
	var dropped networkengine.TankEntryDroppedPayload
	require.NoError(t, json.Unmarshal(stored[3].Payload, &dropped))
	require.Equal(t, networkengine.TankEntryDroppedPayload{TreeID: tree, UserID: child, DroppedAt: dropped.DroppedAt}, dropped)
	require.WithinRange(t, dropped.DroppedAt, before, after)

	out, err = runTreeCmd(t, append([]string{"load", "--tree-type", "matrix"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	require.Equal(t, "loaded tree "+tree+" (1 nodes)\n", out.stdout.String())

	out, err = runTreeCmd(t, append([]string{"place", "--user-id", child, "--parent-id", root,
		"--sponsor-id", root, "--position", "1"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	require.Regexp(t, `^appended event `+eventIDPattern+` at version 5 to stream `+stream+`; projected\nparent: `+root+`\nslot: 1\n$`, out.stdout.String())
	require.Empty(t, out.stderr.String())
	row, err := networkengine.NewPostgresTreeStore(pool).GetNode(t.Context(), tree, child)
	require.NoError(t, err)
	require.NotNil(t, row, "active row of %s", child)
	require.Equal(t, []any{root, 1, root}, []any{*row.ParentID, *row.Position, *row.SponsorID},
		"parent, slot and sponsor of %s", child)

	out, err = runTreeCmd(t, append([]string{"load", "--tree-type", "matrix"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	require.Equal(t, "loaded tree "+tree+" (2 nodes)\n", out.stdout.String())
}

func TestTreeRemove_ABinaryMemberWithTwoChildrenIsRefused(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree, root, child, left, right := testTreeID(584), testUserID(1), testUserID(2), testUserID(3), testUserID(4)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	for _, args := range [][]string{
		{"add-root", "--user-id", root, "--sponsor-id", root, "--tree-type", "binary"},
		{"place", "--user-id", child, "--parent-id", root, "--sponsor-id", root, "--position", "0"},
		{"place", "--user-id", left, "--parent-id", child, "--sponsor-id", child, "--position", "0"},
		{"place", "--user-id", right, "--parent-id", child, "--sponsor-id", child, "--position", "1"},
	} {
		out, err := runTreeCmd(t, append(args, conn...)...)
		require.NoError(t, err, out.stderr.String())
	}

	out, err := runTreeCmd(t, append([]string{"remove", "--user-id", child}, conn...)...)

	require.Error(t, err)
	require.Equal(t, 1, exitCode(err))
	require.Contains(t, out.stderr.String(), "REMOVAL_DOWNLINE_DOES_NOT_FIT")
	require.Contains(t, out.stderr.String(), root+" also has free slots [1]; shortfall 1")
	require.Contains(t, out.stderr.String(), "nothing was appended")
	stored, err := platform.NewPostgresEventStore(pool).ReadStream(t.Context(), "tree-"+tree, 1, 0)
	require.NoError(t, err)
	require.Len(t, stored, 4)
}

func TestTreeMove_MovesABinaryMemberUnderANewParent(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree, root, child, other := testTreeID(12555), testUserID(1), testUserID(2), testUserID(3)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	for _, args := range [][]string{
		{"add-root", "--user-id", root, "--sponsor-id", root, "--tree-type", "binary"},
		{"place", "--user-id", child, "--parent-id", root, "--sponsor-id", root, "--position", "0"},
		{"place", "--user-id", other, "--parent-id", root, "--sponsor-id", root, "--position", "1"},
	} {
		out, err := runTreeCmd(t, append(args, conn...)...)
		require.NoError(t, err, out.stderr.String())
	}

	out, err := runTreeCmd(t, append([]string{"move", "--user-id", other, "--parent-id", child, "--position", "1"}, conn...)...)

	require.NoError(t, err, out.stderr.String())
	var parent string
	var position, depth int
	require.NoError(t, pool.QueryRow(t.Context(),
		`SELECT parent_id::text, position, depth FROM tree_nodes WHERE tree_id = $1 AND user_id = $2 AND removed_at IS NULL`,
		tree, other).Scan(&parent, &position, &depth))
	require.Equal(t, child, parent)
	require.Equal(t, 1, position)
	require.Equal(t, 2, depth)
}

func TestTreeMove_AMoveUnderItsOwnDownlineExitsOneAndAppendsNothing(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree, root, child, grand := testTreeID(12556), testUserID(1), testUserID(2), testUserID(3)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	for _, args := range [][]string{
		{"add-root", "--user-id", root, "--sponsor-id", root, "--tree-type", "unilevel"},
		{"place", "--user-id", child, "--parent-id", root, "--sponsor-id", root},
		{"place", "--user-id", grand, "--parent-id", child, "--sponsor-id", child},
	} {
		out, err := runTreeCmd(t, append(args, conn...)...)
		require.NoError(t, err, out.stderr.String())
	}

	out, err := runTreeCmd(t, append([]string{"move", "--user-id", child, "--parent-id", grand}, conn...)...)

	require.Error(t, err)
	require.Equal(t, 1, exitCode(err))
	require.Contains(t, out.stderr.String(), "step 0 (move) refused: TARGET_INSIDE_OWN_SUBTREE")
	require.Contains(t, out.stderr.String(), "nothing was appended")
	stored, err := platform.NewPostgresEventStore(pool).ReadStream(t.Context(), "tree-"+tree, 1, 0)
	require.NoError(t, err)
	require.Len(t, stored, 3)
}
