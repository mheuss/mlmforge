package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// expectedProtocolVersion is the NDJSON wire semantics this client is built
// for. It is compared exactly, not as a range: a worker can share a schema and
// still disagree about what a field means, so "at least version N" is not a
// question this number can answer.
//
// Changing this number without changing the shared ping contract fixture, or
// the reverse, rejects a worker that is otherwise correct.
//
// Moved to 4 by HEU-699. A change to what a value means is the case the exact
// comparison above exists for.
//
// Moved to 5 by HEU-608. A request that succeeded under 4 may now fail, which
// is why the number had to move.
//
// Moved to 6 by HEU-609. A request that succeeded under 5 may now fail, which
// is why the number had to move.
//
// Moved to 7 by HEU-706. A restore_snapshot request that succeeded under 6 may
// now fail, which is why the number had to move.
//
// Moved to 8 by HEU-743. A restore_snapshot request that succeeded under 7 may
// now fail, which is why the number had to move. The set also moved the other
// way: a payload that failed under 7 may now restore.
//
// Moved to 9 by HEU-726. A commission request carrying a snapshot whose rank is
// the empty string succeeded under 8 and now fails, which is why the number had
// to move.
//
// Moved to 10 by HEU-766. A remove_node response gained a field naming the
// recruits the removal re-sponsored. An added field is normally free, because a
// client that ignores one is still correct. This one is the exception: a client
// that ignores it writes a store that disagrees with the engine about who
// sponsors whom, and nothing reconciles them afterwards.
//
// Moved to 11 by HEU-301. No request that was valid under 10 changes meaning.
// The number moved so a client relying on check_mutation refuses a version-10
// worker at the handshake, rather than meeting UNKNOWN_OP on its first check.
//
// This is the wire contract, not the stored row shape and not the authoring
// format. Two other numbers nearby are also called a version: `detailVersion`
// in commission_detail.go, and the plan schema version in
// schemas/compensation-plan.schema.json. None is coupled to the others.
const expectedProtocolVersion = 33

// maxPingResponseInError bounds how much of an unexpected ping response is
// quoted back in an error. The response is wire data and is otherwise
// unbounded.
const maxPingResponseInError = 64

// ErrProtocolVersionAbsent reports that the ping response carried no
// protocol_version key at all.
var ErrProtocolVersionAbsent = errors.New("worker does not report a protocol version")

// ErrProtocolVersionUnreadable reports that the ping response carried a
// protocol_version key that yielded no usable version.
var ErrProtocolVersionUnreadable = errors.New("worker reported a protocol version this client cannot read")

// ProtocolVersionMismatchError reports a worker whose protocol version differs
// from the one this client was built for. Both numbers are fields so a caller
// can report them without parsing the message.
type ProtocolVersionMismatchError struct {
	Expected int
	Reported int
}

func (e *ProtocolVersionMismatchError) Error() string {
	return fmt.Sprintf(
		"engine protocol version mismatch: client expects %d, worker reports %d",
		e.Expected, e.Reported,
	)
}

// pingResult decodes the ping response.
//
// ProtocolVersion is a pointer so an absent key is distinguishable from an
// explicit 0. A versionless worker and a worker claiming version 0 are
// different failures, and a plain int collapses them into one.
type pingResult struct {
	ProtocolVersion *int `json:"protocol_version"`
}

// PlanIdentityMismatchError reports that the engine calculated under a plan
// the run does not name. Both hashes are fields so a caller can report them
// without parsing the message.
//
// Typed rather than a bare fmt.Errorf, matching ProtocolVersionMismatchError
// above. A caller has to tell this apart from a transport failure with
// errors.As, because the two need opposite handling: this one means do not
// persist, the other means retry.
type PlanIdentityMismatchError struct {
	Expected string
	Reported string
}

func (e *PlanIdentityMismatchError) Error() string {
	return fmt.Sprintf(
		"engine plan identity mismatch: run expects %s, engine reports %s",
		e.Expected, e.Reported,
	)
}

// VerifyPlanIdentity reports whether the engine calculated under the plan the
// run records. A mismatch means the payouts were computed under a plan the run
// does not name, so the caller must not persist the results.
//
// Nothing calls this yet. HEU-592's commission runner owns the wiring. It is
// here rather than there because the comparison can be tested now and the
// runner does not exist. This is not dead code.
// Takes the identity rather than the whole result, so HEU-592's runner can
// verify before deciding whether to hold the earnings at all. Narrowed while
// there is no caller; widening later is easy, narrowing later is not.
func VerifyPlanIdentity(got PlanIdentityDTO, expectedHash string) error {
	if got.Hash != expectedHash {
		return &PlanIdentityMismatchError{
			Expected: expectedHash,
			Reported: got.Hash,
		}
	}
	return nil
}

// EngineClient manages the Rust Network Engine subprocess and provides
// typed methods for all engine operations.
type EngineClient struct {
	transport EngineTransport
}

// NewEngineClient creates a client backed by a subprocess at binaryPath.
// Spawns the worker and verifies it speaks the protocol version this client
// was built for. Transport options are forwarded to the underlying
// StdioTransport, so a caller can opt into observability with
// WithSignalHandler(observer.HandleSignal). Observability stays opt-in — no
// handler is installed by default.
func NewEngineClient(ctx context.Context, binaryPath string, opts ...TransportOption) (*EngineClient, error) {
	transport, err := NewStdioTransport(binaryPath, opts...)
	if err != nil {
		return nil, fmt.Errorf("create transport: %w", err)
	}
	return newCheckedClient(ctx, transport)
}

// newCheckedClient wires a transport into a client and verifies the worker
// speaks the protocol version this client was built for. It closes the
// transport on either failure, so a rejected worker does not leak a subprocess.
//
// It takes an EngineTransport rather than a binary path so a test can present a
// worker reporting any version. NewEngineClient builds its own transport and
// offers no such seam, which would otherwise leave "does construction actually
// check?" unproven.
func newCheckedClient(ctx context.Context, transport EngineTransport) (*EngineClient, error) {
	client := &EngineClient{transport: transport}

	version, err := client.Ping(ctx)
	if err != nil {
		_ = transport.Close()
		return nil, fmt.Errorf("initial ping failed: %w", err)
	}
	if version != expectedProtocolVersion {
		_ = transport.Close()
		return nil, &ProtocolVersionMismatchError{
			Expected: expectedProtocolVersion,
			Reported: version,
		}
	}

	return client, nil
}

// newEngineClientWithTransport wires a transport into a client and performs no
// protocol version check, so a client built this way may be talking to a worker
// whose wire semantics it cannot interpret.
//
// Unexported deliberately: exporting it would hand code outside this package
// an unchecked client.
func newEngineClientWithTransport(transport EngineTransport) *EngineClient {
	return &EngineClient{transport: transport}
}

// Ping asks the worker which NDJSON protocol version it speaks and returns it.
//
// A worker that predates protocol versioning answers with a bare "pong", and a
// malformed one may answer with an object that carries no version. Both are
// versionless and both are an error here: this client cannot confirm what such
// a worker means by any field, so it refuses to guess.
func (c *EngineClient) Ping(ctx context.Context) (int, error) {
	raw, err := c.transport.Call(ctx, "ping", json.RawMessage("null"))
	if err != nil {
		return 0, err
	}

	var result pingResult
	if err := json.Unmarshal(raw, &result); err == nil && result.ProtocolVersion != nil {
		return *result.ProtocolVersion, nil
	}

	// Two different failures with two different remedies, told apart by whether
	// the key is there at all. Decoding cannot tell them apart: an explicit null
	// decodes cleanly and still leaves no version.
	if carriesVersionKey(raw) {
		return 0, fmt.Errorf(
			"%w (responded %s); rebuild the worker binary",
			ErrProtocolVersionUnreadable, renderForError(raw),
		)
	}
	return 0, fmt.Errorf(
		"%w (responded %s); rebuild the worker binary",
		ErrProtocolVersionAbsent, renderForError(raw),
	)
}

// carriesVersionKey reports whether raw is a JSON object holding a
// protocol_version key, whatever its value decodes to.
func carriesVersionKey(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	for name := range fields {
		// Matched the way encoding/json matches a field tag, which is
		// case-insensitively. The accepting path would take any of these
		// spellings, so this has to agree with it about what counts as a
		// version key.
		if strings.EqualFold(name, "protocol_version") {
			return true
		}
	}
	return false
}

// renderForError renders a wire payload for an error message. It is bounded, so
// a large or hostile response cannot produce an unbounded error string, and it
// is never empty or invalid UTF-8, so the text stays readable where it lands.
//
// The bound is a byte count and the payload may hold multi-byte runes, so the
// cut can land mid-rune. Dropping the partial rune is what keeps the result
// printable.
func renderForError(raw json.RawMessage) string {
	if len(raw) == 0 {
		return `""`
	}
	if len(raw) <= maxPingResponseInError {
		return strings.ToValidUTF8(string(raw), "")
	}
	return strings.ToValidUTF8(string(raw[:maxPingResponseInError]), "") + "..."
}

// LoadPlan sends a compensation plan to the worker.
func (c *EngineClient) LoadPlan(ctx context.Context, planJSON json.RawMessage) error {
	_, err := c.transport.Call(ctx, "load_plan", planJSON)
	return err
}

// Stop shuts down the worker process.
func (c *EngineClient) Stop() error {
	return c.transport.Close()
}

// call is the generic dispatch method. Op-specific methods use this
// to marshal params and delegate to the transport.
func (c *EngineClient) call(ctx context.Context, op string, params any) (json.RawMessage, error) {
	data, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("marshal params: %w", err)
	}
	return c.transport.Call(ctx, op, data)
}

// callInto calls an engine operation and unmarshals the result into T.
// Use for operations that return a typed response.
func callInto[T any](c *EngineClient, ctx context.Context, op string, params any) (T, error) {
	var zero T
	result, err := c.call(ctx, op, params)
	if err != nil {
		return zero, err
	}
	var out T
	if err := json.Unmarshal(result, &out); err != nil {
		return zero, fmt.Errorf("unmarshal %s: %w", op, err)
	}
	return out, nil
}

// --- Tree lifecycle methods ---

// CreateTree creates a named tree instance in the engine.
// treeType must be "unilevel" or "binary".
// For matrix trees, use CreateMatrixTree instead.
func (c *EngineClient) CreateTree(ctx context.Context, structure, treeType string) error {
	_, err := c.call(ctx, "create_tree", map[string]string{
		"structure": structure,
		"tree_type": treeType,
	})
	return err
}

// CreateMatrixTree creates a named matrix tree instance in the engine.
// Width is the fixed number of child slots per node (must be >= 2).
// Spillover must be "breadth_first" (the engine rejects "depth_first").
func (c *EngineClient) CreateMatrixTree(ctx context.Context, structure string, width int, spillover string) error {
	_, err := c.call(ctx, "create_tree", map[string]any{
		"structure": structure,
		"tree_type": "matrix",
		"width":     width,
		"spillover": spillover,
	})
	return err
}

// DropStructure removes a named structure and reports whether it existed.
func (c *EngineClient) DropStructure(ctx context.Context, structure string) (bool, error) {
	r, err := callInto[struct {
		Dropped *bool `json:"dropped"`
	}](c, ctx, "drop_structure", map[string]string{"structure": structure})
	if err != nil {
		return false, err
	}
	if r.Dropped == nil {
		return false, errors.New(`drop_structure: response "dropped" is absent or null`)
	}
	return *r.Dropped, nil
}

// --- Tree mutation methods ---

// addRootParams are the add_root params other than the structure.
func addRootParams(userID string, enrolledAt int64) map[string]any {
	return map[string]any{
		"user_id":     userID,
		"enrolled_at": enrolledAt,
	}
}

// AddRoot creates the root node of a tree in the engine.
func (c *EngineClient) AddRoot(ctx context.Context, structure, userID string, enrolledAt int64) error {
	params := addRootParams(userID, enrolledAt)
	params["structure"] = structure
	_, err := c.call(ctx, "add_root", params)
	return err
}

// AddNodeOption configures optional parameters for AddNode.
type AddNodeOption func(map[string]any)

// WithPosition sets the child position (required for binary trees).
func WithPosition(position int) AddNodeOption {
	return func(params map[string]any) {
		params["position"] = position
	}
}

// AddNode adds a child node under parentID in the engine's tree.
// For binary trees, use WithPosition to specify the slot.
func (c *EngineClient) AddNode(ctx context.Context, structure, userID, parentID, sponsorID string, enrolledAt int64, opts ...AddNodeOption) error {
	params := addNodeParams(userID, parentID, sponsorID, enrolledAt, opts)
	params["structure"] = structure
	_, err := c.call(ctx, "add_node", params)
	return err
}

// addNodeParams are the add_node params other than the structure.
func addNodeParams(userID, parentID, sponsorID string, enrolledAt int64, opts []AddNodeOption) map[string]any {
	params := map[string]any{
		"user_id":     userID,
		"parent_id":   parentID,
		"sponsor_id":  sponsorID,
		"enrolled_at": enrolledAt,
	}
	for _, opt := range opts {
		opt(params)
	}
	return params
}

// removeNodeParams are the remove_node params other than the structure.
func removeNodeParams(userID string) map[string]any {
	return map[string]any{"user_id": userID}
}

// RemoveNode removes a leaf node from the tree. The Rust engine
// rejects removal of nodes that have children.
func (c *EngineClient) RemoveNode(ctx context.Context, structure, userID string) ([]Responsored, error) {
	params := removeNodeParams(userID)
	params["structure"] = structure
	r, err := callInto[RemovalResult](c, ctx, "remove_node", params)
	if err != nil {
		return nil, err
	}
	if r.Responsored == nil {
		return nil, fmt.Errorf("remove_node: response has no \"responsored\" key")
	}
	return responsoredFrom(*r.Responsored)
}

// responsoredFrom checks each decoded re-sponsor entry and returns the entries.
func responsoredFrom(entries []responsoredWire) ([]Responsored, error) {
	out := make([]Responsored, 0, len(entries))
	for i, e := range entries {
		if e.UserID == nil {
			return nil, fmt.Errorf("remove_node: responsored entry %d has no \"user_id\"", i)
		}
		if e.NewSponsorID == nil {
			return nil, fmt.Errorf("remove_node: responsored entry for %s has no \"new_sponsor_id\"", *e.UserID)
		}
		out = append(out, Responsored{UserID: *e.UserID, NewSponsorID: *e.NewSponsorID})
	}
	return out, nil
}

// AddMatrixNode adds a node to a matrix tree using automatic spillover placement.
// The engine determines the placement parent via BFS within the sponsor's subtree.
func (c *EngineClient) AddMatrixNode(ctx context.Context, structure, userID, sponsorID string, enrolledAt int64) error {
	_, err := c.call(ctx, "add_node", map[string]any{
		"structure":   structure,
		"user_id":     userID,
		"sponsor_id":  sponsorID,
		"enrolled_at": enrolledAt,
	})
	return err
}

// AddNodeAt places a node at an explicit position in a matrix tree.
// It is the normal matrix path: the live consumer and reload both route
// through it, and it is the path an admin override would take to bypass
// spillover.
//
// The leading parameters match AddNode so the two read the same way at a
// call site. parentID and sponsorID are both strings, so transposing them
// still compiles. TestEngineClient_AddNodeAt_WireParams pins the mapping
// inside this method; call sites need their own assertion.
func (c *EngineClient) AddNodeAt(ctx context.Context, structure, userID, parentID, sponsorID string, position int, enrolledAt int64) error {
	params := addNodeAtParams(userID, parentID, sponsorID, position, enrolledAt)
	params["structure"] = structure
	_, err := c.call(ctx, "add_node_at", params)
	return err
}

// addNodeAtParams are the add_node_at params other than the structure.
func addNodeAtParams(userID, parentID, sponsorID string, position int, enrolledAt int64) map[string]any {
	return map[string]any{
		"user_id":     userID,
		"parent_id":   parentID,
		"sponsor_id":  sponsorID,
		"position":    position,
		"enrolled_at": enrolledAt,
	}
}

// RemoveMatrixNode removes a node from a matrix tree in the given pruning mode
// and reports what the removal changed.
func (c *EngineClient) RemoveMatrixNode(ctx context.Context, structure, userID string, mode PruningMode) (*MatrixRemovalResult, error) {
	params := removeMatrixNodeParams(userID, mode)
	params["structure"] = structure
	w, err := callInto[matrixRemovalWire](c, ctx, "remove_node", params)
	if err != nil {
		return nil, err
	}
	return w.result(userID, mode)
}

// removeMatrixNodeParams are the matrix remove_node params other than the
// structure.
func removeMatrixNodeParams(userID string, mode PruningMode) map[string]any {
	return map[string]any{"user_id": userID, "pruning_mode": string(mode)}
}

// result checks a decoded response to the removal of userID in mode, and
// returns what it reports.
func (w matrixRemovalWire) result(userID string, mode PruningMode) (*MatrixRemovalResult, error) {
	if w.Responsored == nil {
		return nil, fmt.Errorf("remove_node: response has no \"responsored\" key")
	}
	if w.MovedToTank == nil {
		return nil, fmt.Errorf("remove_node: response \"moved_to_tank\" is absent or null")
	}
	if w.Relocated == nil {
		return nil, fmt.Errorf("remove_node: response \"relocated\" is absent or null")
	}
	tank := *w.MovedToTank
	switch mode {
	case PruningHoldingTank:
		if len(tank) == 0 {
			return nil, fmt.Errorf("remove_node: holding_tank removal of %s answered an empty \"moved_to_tank\"", userID)
		}
		if !slices.ContainsFunc(tank, func(u string) bool { return sameUUID(u, userID) }) {
			return nil, fmt.Errorf("remove_node: holding_tank removal of %s answered a \"moved_to_tank\" that lacks it: %v",
				userID, tank)
		}
	case PruningPromoteEarliest:
		if len(tank) != 0 {
			return nil, fmt.Errorf("remove_node: promote_earliest removal of %s answered a non-empty \"moved_to_tank\": %v",
				userID, tank)
		}
	default:
		return nil, fmt.Errorf("remove_node: removal of %s in pruning mode %q has no response check", userID, mode)
	}
	relocated := make([]Relocation, 0, len(*w.Relocated))
	for i, r := range *w.Relocated {
		if r.UserID == nil {
			return nil, fmt.Errorf("remove_node: relocation %d has no \"user_id\"", i)
		}
		if r.ParentID == nil {
			return nil, fmt.Errorf("remove_node: relocation of %s has no \"parent_id\"", *r.UserID)
		}
		if r.Position == nil {
			return nil, fmt.Errorf("remove_node: relocation of %s has no \"position\"", *r.UserID)
		}
		if r.Depth == nil {
			return nil, fmt.Errorf("remove_node: relocation of %s has no \"depth\"", *r.UserID)
		}
		relocated = append(relocated, Relocation{UserID: *r.UserID, ParentID: *r.ParentID,
			Position: *r.Position, Depth: *r.Depth})
	}
	responsored, err := responsoredFrom(*w.Responsored)
	if err != nil {
		return nil, err
	}
	return &MatrixRemovalResult{Removed: w.Removed, Promoted: w.Promoted, Repositioned: w.Repositioned,
		MovedToTank: tank, Relocated: relocated, Responsored: responsored}, nil
}

// --- Mutation checks ---

// Mutation is one tree mutation for CheckMutation.
type Mutation struct {
	op     string
	params map[string]any
}

// CheckAddRoot describes an AddRoot call for CheckMutation.
func CheckAddRoot(userID string, enrolledAt int64) Mutation {
	return Mutation{op: "add_root", params: addRootParams(userID, enrolledAt)}
}

// CheckAddNode describes an AddNode call for CheckMutation.
func CheckAddNode(userID, parentID, sponsorID string, enrolledAt int64, opts ...AddNodeOption) Mutation {
	return Mutation{op: "add_node", params: addNodeParams(userID, parentID, sponsorID, enrolledAt, opts)}
}

// CheckAddNodeAt describes an AddNodeAt call for CheckMutation.
func CheckAddNodeAt(userID, parentID, sponsorID string, position int, enrolledAt int64) Mutation {
	return Mutation{op: "add_node_at", params: addNodeAtParams(userID, parentID, sponsorID, position, enrolledAt)}
}

// CheckRemoveNode describes a RemoveNode call for CheckMutation.
func CheckRemoveNode(userID string) Mutation {
	return Mutation{op: "remove_node", params: removeNodeParams(userID)}
}

// CheckRemoveMatrixNode describes a RemoveMatrixNode call for CheckMutation.
func CheckRemoveMatrixNode(userID string, mode PruningMode) Mutation {
	return Mutation{op: "remove_node", params: removeMatrixNodeParams(userID, mode)}
}

// CheckMutation asks the worker whether a mutation would succeed on the named
// structure, without applying it.
func (c *EngineClient) CheckMutation(ctx context.Context, structure string, m Mutation) error {
	if m.op == "" {
		return errors.New("check_mutation: the Mutation has no op")
	}
	params := make(map[string]any, len(m.params)+2)
	maps.Copy(params, m.params)
	params["structure"] = structure
	params["mutation"] = m.op
	_, err := c.call(ctx, "check_mutation", params)
	return err
}

// PlaceFromTank moves a holding tank entry back into the matrix tree
// at the specified parent and position.
func (c *EngineClient) PlaceFromTank(ctx context.Context, structure, userID, parentID string, position int) error {
	_, err := c.call(ctx, "place_from_tank", map[string]any{
		"structure": structure,
		"user_id":   userID,
		"parent_id": parentID,
		"position":  position,
	})
	return err
}

// GetHoldingTank returns holding tank entries for a matrix tree.
// If sponsorID is non-empty, only entries sponsored by that user are returned.
func (c *EngineClient) GetHoldingTank(ctx context.Context, structure, sponsorID string) ([]HoldingTankEntryDTO, error) {
	params := map[string]any{
		"structure": structure,
	}
	if sponsorID != "" {
		params["sponsor_id"] = sponsorID
	}
	return callInto[[]HoldingTankEntryDTO](c, ctx, "get_holding_tank", params)
}

// --- Tree query methods ---

// GetParent returns the parent of a node, or nil if the node is the root.
func (c *EngineClient) GetParent(ctx context.Context, structure, userID string) (*EngineNode, error) {
	result, err := c.call(ctx, "get_parent", map[string]string{
		"structure": structure,
		"user_id":   userID,
	})
	if err != nil {
		return nil, err
	}

	// The Rust handler returns JSON null for root nodes.
	if string(result) == "null" {
		return nil, nil
	}

	var node EngineNode
	if err := json.Unmarshal(result, &node); err != nil {
		return nil, fmt.Errorf("unmarshal parent: %w", err)
	}
	return &node, nil
}

// GetChildren returns the direct children of a node in position order.
func (c *EngineClient) GetChildren(ctx context.Context, structure, userID string) ([]EngineNode, error) {
	return callInto[[]EngineNode](c, ctx, "get_children", map[string]string{
		"structure": structure,
		"user_id":   userID,
	})
}

// GetUpline returns ancestors from closest to farthest.
// Depth 0 means unlimited. Depth N returns at most N ancestors.
func (c *EngineClient) GetUpline(ctx context.Context, structure, userID string, depth uint32) ([]EngineNode, error) {
	return callInto[[]EngineNode](c, ctx, "get_upline", map[string]any{
		"structure": structure,
		"user_id":   userID,
		"depth":     depth,
	})
}

// GetDownline returns descendants in breadth-first order.
// Depth 0 means unlimited. Depth N returns descendants up to N levels deep.
func (c *EngineClient) GetDownline(ctx context.Context, structure, userID string, depth uint32) ([]EngineNode, error) {
	return callInto[[]EngineNode](c, ctx, "get_downline", map[string]any{
		"structure": structure,
		"user_id":   userID,
		"depth":     depth,
	})
}

// GetPosition returns a full position snapshot for a user, including
// derived data like downline counts and child count.
func (c *EngineClient) GetPosition(ctx context.Context, structure, userID string) (*EnginePosition, error) {
	pos, err := callInto[EnginePosition](c, ctx, "get_position", map[string]string{
		"structure": structure,
		"user_id":   userID,
	})
	if err != nil {
		return nil, err
	}
	return &pos, nil
}

// IsDescendantOf checks whether userID is a descendant of ancestorID.
func (c *EngineClient) IsDescendantOf(ctx context.Context, structure, userID, ancestorID string) (bool, error) {
	result, err := c.call(ctx, "is_descendant_of", map[string]string{
		"structure":   structure,
		"user_id":     userID,
		"ancestor_id": ancestorID,
	})
	if err != nil {
		return false, err
	}

	var resp struct {
		IsDescendant bool `json:"is_descendant"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return false, fmt.Errorf("unmarshal is_descendant: %w", err)
	}
	return resp.IsDescendant, nil
}

// --- Sponsor query methods ---

// GetSponsor returns the sponsor of a node, or nil if the node has no sponsor.
func (c *EngineClient) GetSponsor(ctx context.Context, structure, userID string) (*EngineNode, error) {
	result, err := c.call(ctx, "get_sponsor", map[string]string{
		"structure": structure,
		"user_id":   userID,
	})
	if err != nil {
		return nil, err
	}

	// The Rust handler returns JSON null for the root node (no sponsor).
	if string(result) == "null" {
		return nil, nil
	}

	var node EngineNode
	if err := json.Unmarshal(result, &node); err != nil {
		return nil, fmt.Errorf("unmarshal sponsor: %w", err)
	}
	return &node, nil
}

// GetSponsorUpline returns sponsor ancestors from closest to farthest.
// Depth 0 means unlimited. Depth N returns at most N sponsor ancestors.
func (c *EngineClient) GetSponsorUpline(ctx context.Context, structure, userID string, depth uint32) ([]EngineNode, error) {
	return callInto[[]EngineNode](c, ctx, "get_sponsor_upline", map[string]any{
		"structure": structure,
		"user_id":   userID,
		"depth":     depth,
	})
}

// GetSponsored returns the nodes directly sponsored by the given user.
func (c *EngineClient) GetSponsored(ctx context.Context, structure, userID string) ([]EngineNode, error) {
	return callInto[[]EngineNode](c, ctx, "get_sponsored", map[string]string{
		"structure": structure,
		"user_id":   userID,
	})
}

// --- Commission calculation ---

// CalculateUnilevel runs commission calculation for a unilevel structure.
// Sends snapshots and volume to the engine and returns the earnings.
func (c *EngineClient) CalculateUnilevel(ctx context.Context, req CalculateUnilevelRequest) (CommissionCalculationResultDTO, error) {
	return callInto[CommissionCalculationResultDTO](c, ctx, "calculate_unilevel", req)
}

// CalculateGeneration runs commission calculation for a generation structure.
// Sends snapshots and volume to the engine and returns the earnings.
// Generation runs on a unilevel tree, so a tree-type mismatch error names
// "unilevel" (e.g. "is a binary tree, not a unilevel tree").
func (c *EngineClient) CalculateGeneration(ctx context.Context, req CalculateGenerationRequest) (CommissionCalculationResultDTO, error) {
	return callInto[CommissionCalculationResultDTO](c, ctx, "calculate_generation", req)
}

// CalculateMatrix runs commission calculation for a matrix structure.
// Sends snapshots and volume to the engine and returns the earnings.
func (c *EngineClient) CalculateMatrix(ctx context.Context, req CalculateMatrixRequest, recorded RecordedMatrixShape,
	plan MatrixPlanParams) (CommissionCalculationResultDTO, error) {
	if err := checkMatrixSpillover(req.StructureName, recorded, plan); err != nil {
		return CommissionCalculationResultDTO{}, err
	}
	return callInto[CommissionCalculationResultDTO](c, ctx, "calculate_matrix", req)
}

// CalculateStairstep runs commission calculation for a stairstep structure.
// Sends snapshots and volume to the engine and returns the earnings.
// Stairstep runs on a unilevel tree, so a tree-type mismatch error names
// "unilevel" (e.g. "is a binary tree, not a unilevel tree").
func (c *EngineClient) CalculateStairstep(ctx context.Context, req CalculateStairstepRequest) (CommissionCalculationResultDTO, error) {
	return callInto[CommissionCalculationResultDTO](c, ctx, "calculate_stairstep", req)
}

// CalculateBinaryPairing runs binary pairing commission calculation.
// Sends snapshots, volume, and optional carry-forward state to the engine.
// Returns earnings and updated carry-forward state.
func (c *EngineClient) CalculateBinaryPairing(ctx context.Context, req CalculateBinaryPairingRequest) (*BinaryCalculationResultDTO, error) {
	r, err := callInto[BinaryCalculationResultDTO](c, ctx, "calculate_binary_pairing", req)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// EvaluateRanks asks the worker to compute the qualified rank for every
// distributor in the input set against the loaded plan.
//
// By default the call is stateless (current behavior). Passing
// WithPersistence(periodID, store) causes the result to be persisted to
// the supplied QualificationHistoryStore as a complete replacement of any
// prior result for periodID, in one transaction.
//
// Error contract:
//   - Engine failure: returns (nil, error).
//   - Engine success, persistence not requested: returns (result, nil).
//   - Engine success, store write success: returns (result, nil).
//   - Engine success, store write failure: returns (result, wrapped error).
//     The caller has the engine result and can decide whether to retry the
//     store write. NFR4 guarantees no half-replaced data — the prior
//     period rows are intact.
//   - WithPersistence with empty periodID or nil store: returns (result,
//     wrapped error). No write attempted.
func (c *EngineClient) EvaluateRanks(
	ctx context.Context,
	req EvaluateRanksRequest,
	opts ...EvaluateRanksOption,
) (*EvaluationResultDTO, error) {
	var cfg evaluateRanksConfig
	for _, opt := range opts {
		opt.apply(&cfg)
	}
	r, err := callInto[EvaluationResultDTO](c, ctx, "evaluate_ranks", req)
	if err != nil {
		return nil, err
	}
	if !cfg.persistRequested {
		return &r, nil
	}
	if cfg.persistPeriodID == "" {
		return &r, fmt.Errorf("evaluate_ranks: WithPersistence requires non-empty period_id")
	}
	if cfg.persistStore == nil {
		return &r, fmt.Errorf("evaluate_ranks: WithPersistence requires non-nil store")
	}
	entries, err := evaluationResultToHistoryEntries(&r)
	if err != nil {
		return &r, fmt.Errorf("evaluate_ranks: build history entries: %w", err)
	}
	if err := cfg.persistStore.SaveResult(ctx, cfg.persistPeriodID, entries); err != nil {
		return &r, fmt.Errorf("evaluate_ranks succeeded but history save failed: %w", err)
	}
	return &r, nil
}

// EvaluateRanksOption configures optional behavior of EvaluateRanks.
type EvaluateRanksOption interface {
	apply(*evaluateRanksConfig)
}

type evaluateRanksConfig struct {
	persistRequested bool
	persistPeriodID  string
	persistStore     QualificationHistoryStore
}

// WithPersistence directs EvaluateRanks to persist the result to store
// under periodID after a successful evaluation. periodID must be non-empty
// and a sortable, zero-padded string (e.g., "2026-05", "2026-W21"). store
// must be non-nil. The option is recorded as "persistence requested" even
// when periodID or store are zero values, so an invalid WithPersistence
// call surfaces a wrapped error rather than silently no-op'ing.
func WithPersistence(periodID string, store QualificationHistoryStore) EvaluateRanksOption {
	return persistenceOption{periodID: periodID, store: store}
}

type persistenceOption struct {
	periodID string
	store    QualificationHistoryStore
}

func (o persistenceOption) apply(c *evaluateRanksConfig) {
	c.persistRequested = true
	c.persistPeriodID = o.periodID
	c.persistStore = o.store
}

// --- Board plan methods ---

// CreateBoardPlan creates a board plan structure in the engine.
// Width and height define the board dimensions. Config is the raw JSON
// for BoardPlanConfig (cycle commission, re-entry rules, etc.).
func (c *EngineClient) CreateBoardPlan(ctx context.Context, structure string, width, height int, config json.RawMessage) error {
	_, err := c.call(ctx, "create_board_plan", map[string]any{
		"structure": structure,
		"width":     width,
		"height":    height,
		"config":    json.RawMessage(config),
	})
	return err
}

// BoardAddMember adds a member to a board plan structure.
// The engine places the member using BFS into the oldest board with space.
func (c *EngineClient) BoardAddMember(ctx context.Context, structure, userID, sponsorID string, timestamp int64) (*BoardAddMemberResultDTO, error) {
	r, err := callInto[BoardAddMemberResultDTO](c, ctx, "board_add_member", map[string]any{
		"structure":  structure,
		"user_id":    userID,
		"sponsor_id": sponsorID,
		"timestamp":  timestamp,
	})
	if err != nil {
		return nil, err
	}
	if r.CycleEvents == nil {
		return nil, fmt.Errorf("board_add_member: response has no \"cycle_events\" list (the key is missing or null)")
	}
	return &r, nil
}

// BoardRemoveMember removes a member from a board plan structure.
// Remaining members compact upward to fill the gap.
func (c *EngineClient) BoardRemoveMember(ctx context.Context, structure, userID string, timestamp int64) (*BoardRemoveMemberResultDTO, error) {
	r, err := callInto[BoardRemoveMemberResultDTO](c, ctx, "board_remove_member", map[string]any{
		"structure": structure,
		"user_id":   userID,
		"timestamp": timestamp,
	})
	if err != nil {
		return nil, err
	}
	if r.CycleEvents == nil {
		return nil, fmt.Errorf("board_remove_member: response has no \"cycle_events\" list (the key is missing or null)")
	}
	return &r, nil
}

// BoardCompressInactive compresses inactive members out of their boards.
// Returns which members were removed and any cycle events from the call.
func (c *EngineClient) BoardCompressInactive(ctx context.Context, structure string, memberIDs []string, timestamp int64) (*CompressionResultDTO, error) {
	r, err := callInto[CompressionResultDTO](c, ctx, "board_compress_inactive", map[string]any{
		"structure":  structure,
		"member_ids": memberIDs,
		"timestamp":  timestamp,
	})
	if err != nil {
		return nil, err
	}
	if r.CycleEvents == nil {
		return nil, fmt.Errorf("board_compress_inactive: response has no \"cycle_events\" list (the key is missing or null)")
	}
	return &r, nil
}

// BoardDetectStalled finds boards with no activity since the cutoff timestamp.
func (c *EngineClient) BoardDetectStalled(ctx context.Context, structure string, cutoffTimestamp int64) ([]StalledBoardDTO, error) {
	return callInto[[]StalledBoardDTO](c, ctx, "board_detect_stalled", map[string]any{
		"structure":        structure,
		"cutoff_timestamp": cutoffTimestamp,
	})
}

// BoardDissolve dissolves a stalled board, displacing its members, and returns
// the cycle events of the drain that followed. A full board is refused with
// BOARD_FULL.
func (c *EngineClient) BoardDissolve(ctx context.Context, structure, boardID string, timestamp int64) (*DissolutionResultDTO, error) {
	r, err := callInto[DissolutionResultDTO](c, ctx, "board_dissolve", map[string]any{
		"structure": structure,
		"board_id":  boardID,
		"timestamp": timestamp,
	})
	if err != nil {
		return nil, err
	}
	if r.CycleEvents == nil {
		return nil, fmt.Errorf("board_dissolve: response has no \"cycle_events\" list (the key is missing or null)")
	}
	return &r, nil
}

// BoardGetState returns the full state of a board as raw JSON.
func (c *EngineClient) BoardGetState(ctx context.Context, structure, boardID string) (json.RawMessage, error) {
	result, err := c.call(ctx, "board_get_state", map[string]any{
		"structure": structure,
		"board_id":  boardID,
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// BoardGetMember returns which board a member is on, or nil if not found.
func (c *EngineClient) BoardGetMember(ctx context.Context, structure, userID string) (*BoardMemberInfoDTO, error) {
	result, err := c.call(ctx, "board_get_member", map[string]any{
		"structure": structure,
		"user_id":   userID,
	})
	if err != nil {
		return nil, err
	}

	// The handler returns JSON null when the member is not on any board.
	if string(result) == "null" {
		return nil, nil
	}

	var info BoardMemberInfoDTO
	if err := json.Unmarshal(result, &info); err != nil {
		return nil, fmt.Errorf("unmarshal board member info: %w", err)
	}
	return &info, nil
}

// BoardListBoards returns summaries of all boards in a board plan structure.
func (c *EngineClient) BoardListBoards(ctx context.Context, structure string) ([]BoardSummaryDTO, error) {
	return callInto[[]BoardSummaryDTO](c, ctx, "board_list", map[string]any{
		"structure": structure,
	})
}

// CalculateBoardCommissions computes cycle commissions for a set of board cycle events.
// The named structure's cycling config comes from the loaded plan, so LoadPlan
// must run first. Pass cycle events and prior counts.
func (c *EngineClient) CalculateBoardCommissions(ctx context.Context, req CalculateBoardCommissionsRequest) (*BoardCommissionResultDTO, error) {
	r, err := callInto[BoardCommissionResultDTO](c, ctx, "board_calculate_commissions", req)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// --- Streamline methods ---

// CreateStreamline creates a streamline structure in the engine.
func (c *EngineClient) CreateStreamline(ctx context.Context, structure string, assignmentMode string, enrollmentStreamChoice bool, freezeOnDemotion bool, timestamp int64) error {
	_, err := c.call(ctx, "create_streamline", map[string]any{
		"structure":                structure,
		"assignment_mode":          assignmentMode,
		"enrollment_stream_choice": enrollmentStreamChoice,
		"freeze_on_demotion":       freezeOnDemotion,
		"timestamp":                timestamp,
	})
	return err
}

// StreamlineAddMember adds a member to a streamline structure.
func (c *EngineClient) StreamlineAddMember(ctx context.Context, structure string, req StreamlineAddMemberRequest) (*StreamlineAddMemberResultDTO, error) {
	params := map[string]any{
		"structure":  structure,
		"user_id":    req.UserID,
		"sponsor_id": req.SponsorID,
		"timestamp":  req.Timestamp,
	}
	if req.StreamIDOverride != nil {
		params["stream_id_override"] = *req.StreamIDOverride
	}
	r, err := callInto[StreamlineAddMemberResultDTO](c, ctx, "streamline_add_member", params)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// StreamlineRemoveMember removes a member from all streams.
func (c *EngineClient) StreamlineRemoveMember(ctx context.Context, structure, userID string, timestamp int64) (*StreamlineRemoveMemberResultDTO, error) {
	r, err := callInto[StreamlineRemoveMemberResultDTO](c, ctx, "streamline_remove_member", map[string]any{
		"structure": structure,
		"user_id":   userID,
		"timestamp": timestamp,
	})
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// StreamlineExpandStreams expands a user's stream count on rank promotion.
func (c *EngineClient) StreamlineExpandStreams(ctx context.Context, structure string, req StreamlineExpandRequest) (*StreamlineExpandResultDTO, error) {
	r, err := callInto[StreamlineExpandResultDTO](c, ctx, "streamline_expand_streams", map[string]any{
		"structure":     structure,
		"user_id":       req.UserID,
		"total_allowed": req.TotalAllowed,
		"timestamp":     req.Timestamp,
	})
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// StreamlineUpdateAllowance freezes/unfreezes streams on rank change.
func (c *EngineClient) StreamlineUpdateAllowance(ctx context.Context, structure string, req StreamlineUpdateAllowanceRequest) (*StreamlineFreezeResultDTO, error) {
	r, err := callInto[StreamlineFreezeResultDTO](c, ctx, "streamline_update_allowance", map[string]any{
		"structure":     structure,
		"user_id":       req.UserID,
		"total_allowed": req.TotalAllowed,
		"timestamp":     req.Timestamp,
	})
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// StreamlineListStreams returns summaries of all streams.
func (c *EngineClient) StreamlineListStreams(ctx context.Context, structure string) ([]StreamSummaryDTO, error) {
	return callInto[[]StreamSummaryDTO](c, ctx, "streamline_list_streams", map[string]any{
		"structure": structure,
	})
}

// StreamlineGetMember returns a member's positions across all streams.
func (c *EngineClient) StreamlineGetMember(ctx context.Context, structure, userID string) (*StreamlineMemberInfoDTO, error) {
	r, err := callInto[StreamlineMemberInfoDTO](c, ctx, "streamline_get_member", map[string]any{
		"structure": structure,
		"user_id":   userID,
	})
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// StreamlineGetStream returns a single stream's summary.
func (c *EngineClient) StreamlineGetStream(ctx context.Context, structure string, streamID int) (*StreamSummaryDTO, error) {
	r, err := callInto[StreamSummaryDTO](c, ctx, "streamline_get_stream", map[string]any{
		"structure": structure,
		"stream_id": streamID,
	})
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// CalculateStreamline runs streamline commission calculation.
// Requires LoadPlan first: the plan and structure config come from worker state,
// not the request (HEU-583). Without a loaded plan the worker returns NO_PLAN.
func (c *EngineClient) CalculateStreamline(ctx context.Context, req CalculateStreamlineRequest) (StreamlineCalculationResultDTO, error) {
	return callInto[StreamlineCalculationResultDTO](c, ctx, "calculate_streamline", req)
}

// TakeSnapshot serializes a structure's state for persistence.
// Returns the snapshot result containing tree type and serialized data.
func (c *EngineClient) TakeSnapshot(ctx context.Context, structure string) (*SnapshotResultDTO, error) {
	r, err := callInto[SnapshotResultDTO](c, ctx, "take_snapshot", map[string]any{
		"structure": structure,
	})
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// RestoreSnapshot restores a structure from a snapshot taken in format.
func (c *EngineClient) RestoreSnapshot(ctx context.Context, structure string, format int, treeType string, data json.RawMessage) error {
	_, err := c.call(ctx, "restore_snapshot", map[string]any{
		"structure": structure,
		"format":    format,
		"tree_type": treeType,
		"data":      json.RawMessage(data),
	})
	return err
}
