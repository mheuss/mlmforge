package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/spf13/cobra"
)

// Help text about a change to a streamline.
const (
	streamlineRequestHelp = "It prints its request ID on stderr before it opens the database. One request ID saves at most one change. " +
		"If you do not know whether a change was saved, run the same command again with --request-id and that ID. " +
		"If the change was saved, the command appends nothing and prints the first event's ID and version. " +
		"It does not record the admin ID or reason of the second run. " +
		"It refuses an ID that saved a different change, and one whose event was rejected.\n\n"
	streamlineExitHelp = "Exits 0 when the change is saved and the store was observed current, with any warnings on stderr. " +
		"Exits 3 when the change is saved and the store was not observed current. Exits 1 on any other failure, " +
		"and when it cannot tell whether the saved event was rejected. The cause is on stderr."
	streamlineAdminHelp = "--admin-id names the admin who asks for the change. The event records that ID as unverified. "
)

// changeFlags holds the flags that ask for a change.
type changeFlags struct {
	streamlineID, adminID, requestID, reason string
}

// add adds the flags to cmd. idUsage and reasonUsage are the help of
// --streamline-id and --reason.
func (f *changeFlags) add(cmd *cobra.Command, idUsage, reasonUsage string) {
	addStreamlineFlag(cmd, &f.streamlineID, idUsage)
	addAdminFlag(cmd, &f.adminID)
	addReasonFlag(cmd, &f.reason, reasonUsage)
	cmd.Flags().StringVar(&f.requestID, "request-id", "", "Request ID of an earlier try of this same change (UUID). Leave it out for a new change")
}

// actor checks the flags and returns who asks for the change.
func (f *changeFlags) actor(cmd *cobra.Command, permission string) (networkengine.Actor, error) {
	if err := checkReasonFlag(cmd, f.reason); err != nil {
		return networkengine.Actor{}, err
	}
	if err := checkIDFlags(cmd); err != nil {
		return networkengine.Actor{}, err
	}
	request := uuid.New()
	if cmd.Flags().Changed("request-id") {
		var err error
		if request, err = uuidFlag("request-id", f.requestID); err != nil {
			return networkengine.Actor{}, err
		}
		if request.Version() == 5 {
			return networkengine.Actor{}, fmt.Errorf("--request-id %q is a version 5 UUID, which looks like an event ID", f.requestID)
		}
	}
	return adminActorFor(request, f.adminID, permission), nil
}

// announceRequest returns an opener that prints requestID to warn before it
// opens anything.
func announceRequest(open streamlineOpener, warn io.Writer, requestID string) streamlineOpener {
	return func(ctx context.Context, dbURL, workerPath string) (*streamlineDeps, error) {
		_, _ = fmt.Fprintf(warn, "request ID: %s\n", requestID)
		return open(ctx, dbURL, workerPath)
	}
}

// runStreamlineChange runs one change that actor asks for, and reports it.
func runStreamlineChange(cmd *cobra.Command, resolve flagResolver, open streamlineOpener, writer streamlineWriterFor, actor networkengine.Actor,
	change func(ctx context.Context, w streamlineWriter) (networkengine.WriteResult, error)) error {
	return runStructureCommand(cmd, resolve, announceRequest(open, cmd.ErrOrStderr(), actor.RequestID),
		func(ctx context.Context, deps *streamlineDeps) error {
			res, err := change(ctx, writer(deps))
			return reportWrite(ctx, streamlineKind, cmd.OutOrStdout(), cmd.ErrOrStderr(), annotateWrite(res, deps.timeouts), err)
		})
}

func newStreamlineCreateCmd(resolve flagResolver, open streamlineOpener, writer streamlineWriterFor) *cobra.Command {
	var flags changeFlags
	var plan, planStructureID string

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Save a new streamline with nobody in it",
		Long: "Saves a new streamline with the settings that a pay plan gives one of its structures: " +
			"assignment_mode, per_enrollment_choice and freeze_on_demotion. No command changes them later. " +
			"It refuses a plan structure that is not a streamline, or that has no streams block. " +
			"It refuses a --streamline-id that another saved tree, streamline or board plan has.\n\n" +
			"The plan structure is named by its ID, never by its name. The new streamline is not linked to it. Use mlmforge links create.\n\n" +
			streamlineAdminHelp + streamlineRequestHelp + streamlineExitHelp,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			actor, err := flags.actor(cmd, networkengine.PermissionStreamlineCreate)
			if err != nil {
				return err
			}
			settings, err := readStreamlineSettings(plan, planStructureID, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			return runStreamlineChange(cmd, resolve, open, writer, actor, func(ctx context.Context, w streamlineWriter) (networkengine.WriteResult, error) {
				return w.Create(ctx, networkengine.CreateStreamlineRequest{
					StructureID: flags.streamlineID, Settings: settings, Actor: actor, Reason: flags.reason})
			})
		},
	}
	flags.add(cmd, "ID of the new streamline", "Why the streamline is created. The event records it")
	addPlanFlag(cmd, &plan)
	addPlanStructureFlag(cmd, &planStructureID)
	return cmd
}

// readStreamlineSettings returns the settings that the plan file at path gives
// one of its structures. It writes the plan's warnings to warn.
func readStreamlineSettings(path, planStructureID string, warn io.Writer) (networkengine.StreamlineSettings, error) {
	plan, err := readPlan(path, warn)
	if err != nil {
		return networkengine.StreamlineSettings{}, err
	}
	i := slices.IndexFunc(plan.Structures, func(s config.StructureConfig) bool { return strings.EqualFold(string(s.ID), planStructureID) })
	if i < 0 {
		return networkengine.StreamlineSettings{}, fmt.Errorf("plan %q has no structure with the ID %q", plan.Name, planStructureID)
	}
	set, err := plan.StreamlineSettings(plan.Structures[i].ID)
	if err != nil {
		return networkengine.StreamlineSettings{}, fmt.Errorf("plan %q: %w", plan.Name, err)
	}
	return networkengine.StreamlineSettings{AssignmentMode: set.AssignmentMode, EnrollmentStreamChoice: set.PerEnrollmentChoice,
		FreezeOnDemotion: set.FreezeOnDemotion}, nil
}
