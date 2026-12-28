package main

import (
	"context"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/spf13/cobra"
)

func newStreamlineRejectEventCmd(resolve flagResolver, open streamlineOpener, writer streamlineWriterFor) *cobra.Command {
	var id, eventID, adminID, reason string

	cmd := &cobra.Command{
		Use:   "reject-event",
		Short: "Reject a streamline's last event, when it cannot be applied",
		Long: "Appends one streamline.event_rejected event that names the stream's last event, and then tries to project it. " +
			"The streamline is then as it was before the rejected event. " +
			"The command first tries the event once more, and refuses unless that attempt shows that the event cannot apply. " +
			"The event that created the streamline cannot be rejected.\n\n" +
			"--admin-id names the admin who asks for the change. The rejection records that ID as unverified. " +
			"The command prints its request ID on stderr before it opens the database. A rejection that it appends records that ID.\n\n" +
			"While the rejection is the stream's last event, a second run for the rejected event appends nothing. " +
			"If the rejection was not projected, that run tries to project it. " +
			"It still needs --admin-id and --reason. It does not record them or its request ID, and the rejection keeps its own. " +
			"Once a later change is saved, a run for the rejected event is refused.\n\n" +
			"Exits 0 when the rejection was projected without error or was already projected, or when its projection returned an error and the store was then observed at or past it. " +
			"Exits 3 when the rejection is in the stream, its projection returned an error, and the store was not then observed at or past it. Run the command again to project it. " +
			"Exits 1 on any other failure. The cause is on stderr. " +
			"If the command could not confirm that the rejection was saved, run it again.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkReasonFlag(cmd, reason); err != nil {
				return err
			}
			if err := checkIDFlags(cmd); err != nil {
				return err
			}
			req := networkengine.StreamlineRejectRequest{StructureID: id, EventID: eventID, Reason: reason,
				Actor: adminActor(adminID, networkengine.PermissionStreamlineRejectEvent)}
			return runStructureCommand(cmd, resolve, announceRequest(open, cmd.ErrOrStderr(), req.Actor.RequestID),
				func(ctx context.Context, deps *streamlineDeps) error {
					res, err := writer(deps).Reject(ctx, req)
					return reportReject(ctx, streamlineKind, cmd.OutOrStdout(), cmd.ErrOrStderr(), annotateReject(res, deps.timeouts, err), err)
				})
		},
	}
	addStreamlineFlag(cmd, &id, "Streamline whose stream ends with the event")
	cmd.Flags().StringVar(&eventID, "event-id", "", "The stream's last event, to reject (UUID)")
	addAdminFlag(cmd, &adminID)
	addReasonFlag(cmd, &reason, "Why the event is rejected. The rejection records it")
	_ = cmd.MarkFlagRequired("event-id")
	_ = cmd.MarkFlagRequired("reason")
	return cmd
}
