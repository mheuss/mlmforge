package main

import (
	"context"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/spf13/cobra"
)

// rejectEventLong is reject-event's help text.
const rejectEventLong = "Opens a database pool, starts the engine worker, and appends one tree.event_rejected event naming the stream's last event, then tries to project it. " +
	"A rejection undoes the event's change to the tree. A row the event left is soft-deleted. " +
	"Rejecting a removal leaves the user in the tree. " +
	"Rejecting a placement that took its user out of the holding tank puts them back in it. " +
	"The tree type and matrix shape that version 1 records still apply after its root is rejected. " +
	"--admin-id names the admin who asks for the change. The rejection records that ID as unverified. " +
	"The command first tries the event once more, and refuses unless that attempt fails in a way that shows the event cannot apply. " +
	"Exits 0 when the rejection was projected without error or was already projected, or when its projection returned an error and the store was then observed at or past it. " +
	"Exits 3 when it appended or found a pending rejection, its projection returned an error, and the store was not then observed at or past it; run the command again to project it. " +
	"On a rerun that finds a rejection already in the stream, --admin-id and --reason are required but not recorded: nothing is appended, and the rejection keeps its own admin and reason. " +
	"Exits 1 on any other failure, including when it refused and appended nothing, or when it could not confirm whether its append landed. The cause is on stderr."

func newTreeRejectEventCmd(resolve flagResolver, open depsOpener, writer writerFor) *cobra.Command {
	var treeID, eventID, adminID, reason string

	cmd := &cobra.Command{
		Use:          "reject-event",
		Short:        "Append a rejection of a tree stream's last event and try to project it",
		Long:         rejectEventLong,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkReasonFlag(cmd, reason); err != nil {
				return err
			}
			req := networkengine.RejectRequest{TreeID: treeID, EventID: eventID, Reason: reason,
				Actor: adminActor(adminID, networkengine.PermissionTreeRejectEvent)}
			return runStructureCommand(cmd, resolve, open, func(ctx context.Context, deps *treeDeps) error {
				res, err := writer(deps).Reject(ctx, req)
				return reportReject(ctx, treeKind, cmd.OutOrStdout(), cmd.ErrOrStderr(), annotateReject(res, deps.timeouts, err), err)
			})
		},
	}
	cmd.Flags().StringVar(&treeID, "tree-id", "", "Tree whose stream ends with the event (UUID)")
	cmd.Flags().StringVar(&eventID, "event-id", "", "The stream's last event, to reject (UUID)")
	addAdminFlag(cmd, &adminID)
	addReasonFlag(cmd, &reason, "Why the event is rejected, recorded in the rejection")
	for _, name := range []string{"tree-id", "event-id", "reason"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}
