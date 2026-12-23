package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/spf13/cobra"
)

// treeWriter is the surface the write commands drive.
type treeWriter interface {
	AddRoot(ctx context.Context, r networkengine.AddRootRequest) (networkengine.WriteResult, error)
	Place(ctx context.Context, r networkengine.PlaceRequest) (networkengine.WriteResult, error)
	PlaceFromTank(ctx context.Context, r networkengine.PlaceFromTankRequest) (networkengine.WriteResult, error)
	DropFromTank(ctx context.Context, r networkengine.TankDropRequest) (networkengine.WriteResult, error)
	Remove(ctx context.Context, r networkengine.RemoveRequest) (networkengine.WriteResult, error)
	Move(ctx context.Context, r networkengine.MoveRequest) (networkengine.WriteResult, error)
	Reject(ctx context.Context, r networkengine.RejectRequest) (networkengine.RejectResult, error)
}

// writerFor builds the writer a write command drives.
type writerFor func(deps *treeDeps) treeWriter

// timeFlag reads value, given to cmd's flag name, as an RFC 3339 time. A flag
// that was not given returns the zero time.
func timeFlag(cmd *cobra.Command, name, value string) (time.Time, error) {
	if !cmd.Flags().Changed(name) {
		return time.Time{}, nil
	}
	if value == "" {
		return time.Time{}, fmt.Errorf("--%s was given an empty value", name)
	}
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("--%s %q is not an RFC 3339 time: %w", name, value, err)
	}
	if t.IsZero() {
		return time.Time{}, fmt.Errorf("--%s %q is the zero time", name, value)
	}
	return t.UTC(), nil
}

// reportWrite prints a write's outcome and returns the error to report.
func reportWrite(ctx context.Context, out, warn io.Writer, res networkengine.WriteResult, err error) error {
	printRedelivered(out, res.CaughtUp, "")
	var notCurrent error
	if err == nil {
		projected := "projected"
		if res.ProjectionErr != nil {
			projected = "projection returned an error"
		}
		_, _ = fmt.Fprintf(out, "appended event %s at version %d to stream %s; %s\n",
			res.EventID, res.Version, res.Stream, projected)
		printPlacement(out, res)
		if res.ProjectionErr != nil {
			notCurrent = warnProjection(warn, res)
		}
	}
	printWarnings(warn, res.Warnings)
	printReleaseWarning(warn, res.ReleaseErr)
	if err == nil {
		return notCurrent
	}
	var unrecorded *networkengine.RefusalNotRecordedError
	if errors.As(err, &unrecorded) {
		return &exitCodeError{code: exitRefusalNotRecorded, err: err}
	}
	if res.Refusal != nil {
		_, _ = fmt.Fprintf(out, "recorded the refusal as event %s in stream %s\n", res.Refusal.EventID, res.Refusal.Stream)
		return err
	}
	var unknown *networkengine.AppendOutcomeUnknownError
	if errors.As(err, &unknown) || ctx.Err() == nil {
		return err
	}
	return fmt.Errorf("the command's context ended (%v) and no append was confirmed: %w", context.Cause(ctx), err)
}

// printPlacement prints the place an appended event records, when it records one.
func printPlacement(out io.Writer, res networkengine.WriteResult) {
	if res.Placed == nil {
		return
	}
	if res.ProjectionErr != nil {
		_, _ = fmt.Fprintln(out, "the event records this place:")
	}
	_, _ = fmt.Fprintf(out, "parent: %s\n", res.Placed.ParentID)
	if res.Placed.Slot != nil {
		_, _ = fmt.Fprintf(out, "slot: %d\n", *res.Placed.Slot)
	}
}

// warnProjection prints what a write observed after its projection returned an
// error, and returns the error to report.
func warnProjection(warn io.Writer, res networkengine.WriteResult) error {
	head := fmt.Sprintf("warning: event %s at version %d was appended and its projection returned an error: %s.",
		res.EventID, res.Version, res.ProjectionErr)
	notCurrent := &exitCodeError{code: exitNotCurrent, err: fmt.Errorf(
		"event %s at version %d was appended and the store was not observed current", res.EventID, res.Version)}
	obs := res.Observed
	switch {
	case obs == nil:
		_, _ = fmt.Fprintf(warn, "%s The tree's projected version was not read.\n", head)
		return notCurrent
	case obs.Err != nil:
		_, _ = fmt.Fprintf(warn, "%s The tree's projected version could not be read: %s.\n", head, obs.Err)
		return notCurrent
	}
	seen := fmt.Sprintf("The tree's projected version is %d.", obs.Version)
	if !obs.Found {
		seen = "The tree has no projection row."
	}
	if obs.Found && obs.Version >= res.Version {
		_, _ = fmt.Fprintf(warn, "%s %s\n", head, seen)
		var mismatch *networkengine.RemovalMismatchError
		if errors.As(res.ProjectionErr, &mismatch) {
			return &exitCodeError{code: exitNotCurrent, err: fmt.Errorf(
				"event %s at version %d was appended and its removal's tombstone matched %d of the %d users the event removes",
				res.EventID, res.Version, mismatch.Matched, len(mismatch.Users))}
		}
		return nil
	}
	if obs.Version == res.Version-1 {
		seen += " The next write or tree load of this tree redelivers it."
	}
	_, _ = fmt.Fprintf(warn, "%s %s\n", head, seen)
	return notCurrent
}

// printRedelivered prints the redelivered-event line, when there was one.
func printRedelivered(out io.Writer, ev *networkengine.CaughtUpEvent, suffix string) {
	if ev == nil {
		return
	}
	_, _ = fmt.Fprintf(out, "redelivered event %s at version %d%s\n", ev.EventID, ev.Version, suffix)
}

// printReleaseWarning prints a failed lock release, when there was one.
func printReleaseWarning(warn io.Writer, err error) {
	if err == nil {
		return
	}
	_, _ = fmt.Fprintf(warn, "warning: releasing the tree lock reported: %s\n", err)
}

// printWarnings writes each warning a result carries.
func printWarnings(warn io.Writer, warnings []string) {
	for _, w := range warnings {
		_, _ = fmt.Fprintf(warn, "warning: %s\n", w)
	}
}

func newTreeAddRootCmd(resolve flagResolver, open depsOpener, writer writerFor) *cobra.Command {
	var treeID, userID, sponsorID, treeType, spillover, enrolledAt, adminID, reason string
	var width int

	cmd := &cobra.Command{
		Use:   "add-root",
		Short: "Append a tree's root_added event and try to project it",
		Long: "Opens a database pool, starts the engine worker, appends one tree.root_added event, tries to project it, and exits. " +
			"--admin-id names the admin who asks for the change. The event records that ID as unverified. " +
			"With no --enrolled-at, the event records the current time as the enrollment time. A typed --enrolled-at needs a --reason. " +
			"The tree type and matrix flags shape the tree when its stream is empty. After that the stream's first event decides the shape, " +
			"and a type or matrix flag that differs from it is refused. " +
			"Exits 0 when the event was appended and the store was observed current, with any warnings on stderr. " +
			"Exits 3 when the event was appended and the store was not observed current. Exits 1 when no append was confirmed.",
		Args: cobra.NoArgs,
		// Moving this to the tree group leaves a real invocation dumping
		// usage after the error line.
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkReasonFlag(cmd, reason); err != nil {
				return err
			}
			at, err := timeFlag(cmd, "enrolled-at", enrolledAt)
			if err != nil {
				return err
			}
			req := networkengine.AddRootRequest{
				TreeID: treeID, UserID: userID, SponsorID: sponsorID, TreeType: treeType, EnrolledAt: at,
				Actor: adminActor(adminID, networkengine.PermissionTreeAddRoot), Reason: reason,
			}
			if cmd.Flags().Changed("matrix-width") {
				req.MatrixWidth = &width
			}
			if cmd.Flags().Changed("matrix-spillover") {
				req.MatrixSpillover = &spillover
			}
			return runTreeCommand(cmd, resolve, open, func(ctx context.Context, deps *treeDeps) error {
				res, err := writer(deps).AddRoot(ctx, req)
				return reportWrite(ctx, cmd.OutOrStdout(), cmd.ErrOrStderr(), annotateWrite(res, deps.timeouts), err)
			})
		},
	}
	cmd.Flags().StringVar(&treeID, "tree-id", "", "Tree to write (UUID)")
	cmd.Flags().StringVar(&userID, "user-id", "", "Root user (UUID)")
	cmd.Flags().StringVar(&sponsorID, "sponsor-id", "", "Root user's sponsor (UUID)")
	cmd.Flags().StringVar(&treeType, "tree-type", "", "unilevel, binary or matrix")
	cmd.Flags().IntVar(&width, "matrix-width", 0, "Matrix width (matrix trees only)")
	cmd.Flags().StringVar(&spillover, "matrix-spillover", "", "Matrix spillover rule (matrix trees only)")
	cmd.Flags().StringVar(&enrolledAt, "enrolled-at", "", "Enrollment time, RFC 3339 (default now, in UTC). Needs --reason")
	addAdminFlag(cmd, &adminID)
	addReasonFlag(cmd, &reason, "Why the change is made. The event records it. Required with --enrolled-at")
	for _, name := range []string{"tree-id", "user-id", "sponsor-id", "tree-type"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}

func newTreePlaceCmd(resolve flagResolver, open depsOpener, writer writerFor) *cobra.Command {
	var treeID, userID, parentID, sponsorID, enrolledAt, adminID, reason string
	var position int

	cmd := &cobra.Command{
		Use:   "place",
		Short: "Append a placement and try to project it",
		Long: "Opens a database pool, starts the engine worker, appends one tree.node_placed event, tries to project it, and exits. " +
			"--admin-id names the admin who asks for the change. The event records that ID as unverified. " +
			"With no --enrolled-at, the event records the current time as the enrollment time. A typed --enrolled-at needs a --reason. " +
			"Unilevel trees take --parent-id and no --position. Binary trees need both. A matrix tree takes both or neither. Slots count from 0. " +
			"With neither, the user takes the first open slot below --sponsor-id, searched breadth-first. " +
			"It prints the parent and the slot the event records. A unilevel tree has no slot. " +
			"A user who is in neither the tree nor its holding tank, under a sponsor who is not in the tree, is refused with SPONSOR_NOT_IN_TREE. " +
			"That refusal is recorded as a placement.refused event. " +
			"Exits 0 when the event was appended and the store was observed current, with any warnings on stderr. " +
			"Exits 3 when the event was appended and the store was not observed current. Exits 1 when no append was confirmed. " +
			"The exception is a placement.refused event that was not confirmed as recorded. That case exits 4. A refusal that was recorded exits 1.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkReasonFlag(cmd, reason); err != nil {
				return err
			}
			if cmd.Flags().Changed("parent-id") && parentID == "" {
				return errors.New("--parent-id was given an empty value")
			}
			if cmd.Flags().Changed("position") && parentID == "" {
				return errors.New("--position was given with no --parent-id")
			}
			at, err := timeFlag(cmd, "enrolled-at", enrolledAt)
			if err != nil {
				return err
			}
			req := networkengine.PlaceRequest{
				TreeID: treeID, UserID: userID, ParentID: parentID, SponsorID: sponsorID, EnrolledAt: at,
				Actor: adminActor(adminID, networkengine.PermissionTreePlace), Reason: reason,
			}
			if cmd.Flags().Changed("position") {
				req.Position = &position
			}
			return runTreeCommand(cmd, resolve, open, func(ctx context.Context, deps *treeDeps) error {
				res, err := writer(deps).Place(ctx, req)
				return reportWrite(ctx, cmd.OutOrStdout(), cmd.ErrOrStderr(), annotateWrite(res, deps.timeouts), err)
			})
		},
	}
	cmd.Flags().StringVar(&treeID, "tree-id", "", "Tree to write (UUID)")
	cmd.Flags().StringVar(&userID, "user-id", "", "User to place (UUID)")
	cmd.Flags().StringVar(&parentID, "parent-id", "", "Parent to place under (UUID). Leave out both --parent-id and --position to let a matrix tree choose the slot")
	cmd.Flags().StringVar(&sponsorID, "sponsor-id", "", "Sponsor (UUID)")
	cmd.Flags().IntVar(&position, "position", 0, "Slot under the parent (matrix and binary trees only)")
	cmd.Flags().StringVar(&enrolledAt, "enrolled-at", "", "Enrollment time, RFC 3339 (default now, in UTC). Needs --reason")
	addAdminFlag(cmd, &adminID)
	addReasonFlag(cmd, &reason, "Why the change is made. The event records it. Required with --enrolled-at")
	for _, name := range []string{"tree-id", "user-id", "sponsor-id"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}

func newTreePlaceFromTankCmd(resolve flagResolver, open depsOpener, writer writerFor) *cobra.Command {
	var treeID, userID, parentID, adminID, reason string
	var position int
	var skipWaitingSponsor bool

	cmd := &cobra.Command{
		Use:   "place-from-tank",
		Short: "Append a placement of a user in the holding tank and try to project it",
		Long: "Opens a database pool, starts the engine worker, appends one tree.node_placed event for a user in the tree's holding tank, tries to project it, and exits. " +
			"--admin-id names the admin who asks for the change. The event records that ID as unverified. " +
			"The user's sponsor is the first sponsor up their recorded sponsor history who is still in the tree. " +
			"When the search up that history reaches a sponsor who is waiting in the tank before one who is in the tree, it refuses with SPONSOR_IN_HOLDING_TANK and names them. " +
			"Place that sponsor first, or give --skip-waiting-sponsor. " +
			"--skip-waiting-sponsor skips every waiting sponsor up the line, not only the direct one. " +
			"When the search runs out of recorded sponsors, it refuses with NO_SURVIVING_SPONSOR. A refused user stays in the tank. " +
			"The NO_SURVIVING_SPONSOR refusal is recorded as a placement.refused event. The SPONSOR_IN_HOLDING_TANK refusal is not. " +
			"The user keeps the enrollment time their tank entry holds. " +
			"The tree must be a matrix. " +
			"Give --parent-id and --position together, or neither. Slots count from 0. " +
			"With neither, the user takes the first open slot below their new sponsor, searched breadth-first. " +
			"It prints the parent and the slot the event records. " +
			"Exits 0 when the event was appended and the store was observed current, with any warnings on stderr. " +
			"Exits 3 when the event was appended and the store was not observed current. Exits 1 when no append was confirmed. " +
			"The exception is a placement.refused event that was not confirmed as recorded. That case exits 4. A refusal that was recorded exits 1.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkReasonFlag(cmd, reason); err != nil {
				return err
			}
			if cmd.Flags().Changed("parent-id") && parentID == "" {
				return errors.New("--parent-id was given an empty value")
			}
			if cmd.Flags().Changed("position") && parentID == "" {
				return errors.New("--position was given with no --parent-id")
			}
			req := networkengine.PlaceFromTankRequest{TreeID: treeID, UserID: userID, ParentID: parentID,
				SkipWaitingSponsor: skipWaitingSponsor,
				Actor:              adminActor(adminID, networkengine.PermissionTreePlaceFromTank), Reason: reason}
			if cmd.Flags().Changed("position") {
				req.Position = &position
			}
			return runTreeCommand(cmd, resolve, open, func(ctx context.Context, deps *treeDeps) error {
				res, err := writer(deps).PlaceFromTank(ctx, req)
				return reportWrite(ctx, cmd.OutOrStdout(), cmd.ErrOrStderr(), annotateWrite(res, deps.timeouts), err)
			})
		},
	}
	cmd.Flags().StringVar(&treeID, "tree-id", "", "Tree to write (UUID)")
	cmd.Flags().StringVar(&userID, "user-id", "", "User in the holding tank to place (UUID)")
	cmd.Flags().StringVar(&parentID, "parent-id", "", "Parent to place under (UUID). Leave out both --parent-id and --position to let the tree choose the slot")
	cmd.Flags().IntVar(&position, "position", 0, "Slot under the parent")
	cmd.Flags().BoolVar(&skipWaitingSponsor, "skip-waiting-sponsor", false,
		"Skip every sponsor up the line who is in the holding tank, not only the direct one")
	addAdminFlag(cmd, &adminID)
	addReasonFlag(cmd, &reason, "Why the change is made. The event records it")
	for _, name := range []string{"tree-id", "user-id"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}

func newTreeDropFromTankCmd(resolve flagResolver, open depsOpener, writer writerFor) *cobra.Command {
	var treeID, userID, adminID, reason string

	cmd := &cobra.Command{
		Use:   "drop-from-tank",
		Short: "Append a drop of a user from the holding tank and try to project it",
		Long: "Opens a database pool, starts the engine worker, appends one tree.tank_entry_dropped event for a user in the tree's holding tank, tries to project it, and exits. " +
			"--admin-id names the admin who asks for the change. The event records that ID as unverified. " +
			"--reason is required and the event records it. The event records the current time, and no flag sets another. " +
			"Projecting it closes the user's active tank entry. It changes no tree node and no other user's tank entry. " +
			"A user with no active tank entry is refused with USER_NOT_IN_HOLDING_TANK. " +
			"The tree must be a matrix. " +
			"A dropped user can enroll again with tree place. " +
			"Exits 0 when the event was appended and the store was observed current, with any warnings on stderr. " +
			"Exits 3 when the event was appended and the store was not observed current. Exits 1 when no append was confirmed.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkReasonFlag(cmd, reason); err != nil {
				return err
			}
			req := networkengine.TankDropRequest{TreeID: treeID, UserID: userID,
				Actor: adminActor(adminID, networkengine.PermissionTreeDropFromTank), Reason: reason}
			return runTreeCommand(cmd, resolve, open, func(ctx context.Context, deps *treeDeps) error {
				res, err := writer(deps).DropFromTank(ctx, req)
				return reportWrite(ctx, cmd.OutOrStdout(), cmd.ErrOrStderr(), annotateWrite(res, deps.timeouts), err)
			})
		},
	}
	cmd.Flags().StringVar(&treeID, "tree-id", "", "Tree to write (UUID)")
	cmd.Flags().StringVar(&userID, "user-id", "", "User in the holding tank to drop (UUID)")
	addAdminFlag(cmd, &adminID)
	addReasonFlag(cmd, &reason, "Why the user is dropped")
	for _, name := range []string{"tree-id", "user-id", "reason"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}

func newTreeRemoveCmd(resolve flagResolver, open depsOpener, writer writerFor) *cobra.Command {
	var treeID, userID, pruningMode, adminID, reason string

	cmd := &cobra.Command{
		Use:   "remove",
		Short: "Append a node's removal and try to project it",
		Long: "Opens a database pool, starts the engine worker, appends one tree.nodes_changed event, tries to project it, and exits. " +
			"--admin-id names the admin who asks for the change. The event records that ID as unverified. " +
			"--reason is required and the event records it. The event records the current time, and no flag sets another. " +
			"--pruning-mode is optional. With none, or with attach, the removed member's children move to its placement parent. " +
			"An attach removal from a binary or matrix tree is refused when more than one child would need the freed slot. " +
			"The refusal's code is REMOVAL_DOWNLINE_DOES_NOT_FIT. " +
			"That refusal is recorded as a placement.refused event. " +
			"To make room, move children elsewhere with `mlmforge tree move` first. " +
			"A matrix tree also takes promote_earliest or holding_tank. Any other tree refuses those. " +
			"Exits 0 when the event was appended and the store was observed current, with any warnings on stderr. " +
			"The exception is a removal whose tombstone matched fewer active rows than the users the event removes. " +
			"That case exits 3 even when the store was observed current. " +
			"Exits 3 when the event was appended and the store was not observed current. Exits 1 when no append was confirmed. " +
			"The exception is a placement.refused event that was not confirmed as recorded. That case exits 4. A refusal that was recorded exits 1.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkReasonFlag(cmd, reason); err != nil {
				return err
			}
			req := networkengine.RemoveRequest{TreeID: treeID, UserID: userID,
				PruningMode: networkengine.PruningMode(pruningMode),
				Actor:       adminActor(adminID, networkengine.PermissionTreeRemove), Reason: reason}
			return runTreeCommand(cmd, resolve, open, func(ctx context.Context, deps *treeDeps) error {
				res, err := writer(deps).Remove(ctx, req)
				return reportWrite(ctx, cmd.OutOrStdout(), cmd.ErrOrStderr(), annotateWrite(res, deps.timeouts), err)
			})
		},
	}
	cmd.Flags().StringVar(&treeID, "tree-id", "", "Tree to write (UUID)")
	cmd.Flags().StringVar(&userID, "user-id", "", "User to remove (UUID)")
	cmd.Flags().StringVar(&pruningMode, "pruning-mode", "",
		"Removal mode: attach, the default, or for a matrix tree promote_earliest or holding_tank")
	addAdminFlag(cmd, &adminID)
	addReasonFlag(cmd, &reason, "Why the user is removed")
	for _, name := range []string{"tree-id", "user-id", "reason"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}

func newTreeMoveCmd(resolve flagResolver, open depsOpener, writer writerFor) *cobra.Command {
	var treeID, userID, parentID, adminID, reason string
	var position int

	cmd := &cobra.Command{
		Use:   "move",
		Short: "Append a member's move and try to project it",
		Long: "Opens a database pool, starts the engine worker, appends one tree.nodes_changed event that moves --user-id under --parent-id, tries to project it, and exits. " +
			"--admin-id names the admin who asks for the change. The event records that ID as unverified. " +
			"--reason is required and the event records it. The event records the current time, and no flag sets another. " +
			"The member's downline moves with it. The member's sponsor does not change. " +
			"A unilevel tree takes no --position. The member goes after the new parent's existing children. " +
			"Binary and matrix trees need --position. Slots count from 0. A matrix move takes the named slot and no spillover. " +
			"A move that changes neither the parent nor the slot is refused. Unilevel has no slot, so only the parent counts. The engine refuses a move of the root, a move into a taken slot, and a move under the member's own downline. " +
			"Exits 0 when the event was appended and the store was observed current, with any warnings on stderr. " +
			"Exits 3 when the event was appended and the store was not observed current. Exits 1 when no append was confirmed.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkReasonFlag(cmd, reason); err != nil {
				return err
			}
			req := networkengine.MoveRequest{TreeID: treeID, UserID: userID, ParentID: parentID,
				Actor: adminActor(adminID, networkengine.PermissionTreeMove), Reason: reason}
			if cmd.Flags().Changed("position") {
				req.Position = &position
			}
			return runTreeCommand(cmd, resolve, open, func(ctx context.Context, deps *treeDeps) error {
				res, err := writer(deps).Move(ctx, req)
				return reportWrite(ctx, cmd.OutOrStdout(), cmd.ErrOrStderr(), annotateWrite(res, deps.timeouts), err)
			})
		},
	}
	cmd.Flags().StringVar(&treeID, "tree-id", "", "Tree to write (UUID)")
	cmd.Flags().StringVar(&userID, "user-id", "", "User to move (UUID)")
	cmd.Flags().StringVar(&parentID, "parent-id", "", "New parent (UUID)")
	cmd.Flags().IntVar(&position, "position", 0, "Slot under the new parent (matrix and binary trees only)")
	addAdminFlag(cmd, &adminID)
	addReasonFlag(cmd, &reason, "Why the user is moved")
	for _, name := range []string{"tree-id", "user-id", "parent-id", "reason"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}
