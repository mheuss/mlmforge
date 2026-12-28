package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/spf13/cobra"
)

// Help text about a change to a streamline.
const (
	streamlineRerunHelp = "It prints its request ID on stderr before it opens the database. One request ID saves at most one change. " +
		"If you do not know whether a change was saved, run the same command again with --request-id and that ID. "
	streamlineRepeatHelp = "If the change was saved, the command appends nothing, does not record this run's admin ID or reason, " +
		"and prints the first event's ID and version. " +
		"It refuses an ID that saved a different change, and one whose event was rejected.\n\n"
	streamlineRequestHelp = streamlineRerunHelp + streamlineRepeatHelp
	streamlineExitHelp    = "Exits 0 when the change is saved and the store was observed current, with any warnings on stderr. " +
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

func newStreamlineJoinCmd(resolve flagResolver, open streamlineOpener, writer streamlineWriterFor) *cobra.Command {
	var flags changeFlags
	var userID, sponsorID, enrolledAt string
	var streamID uint32

	cmd := &cobra.Command{
		Use:   "join",
		Short: "Add a person to a streamline",
		Long: "Adds a person at the bottom of one of their sponsor's streams. The streamline's assignment_mode chooses the stream. " +
			"When its per_enrollment_choice is true, --stream-id can name the stream instead. " +
			"The first person in an empty streamline has no sponsor and opens a stream. Everyone else needs a --sponsor-id.\n\n" +
			"With no --enrolled-at, the event records the current time as the enrollment time. A typed --enrolled-at needs a --reason. " +
			"For a join that was saved before, the command prints the enrollment time that was saved.\n\n" +
			streamlineAdminHelp + streamlineRequestHelp +
			"A sponsor who is not in the streamline is refused, and the refusal is saved as a streamline.join_refused event.\n\n" +
			"Exits 4 when a refusal was not confirmed as saved. " + streamlineExitHelp,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			actor, err := flags.actor(cmd, networkengine.PermissionStreamlineJoin)
			if err != nil {
				return err
			}
			at, err := timeFlag(cmd, "enrolled-at", enrolledAt)
			if err != nil {
				return err
			}
			if !at.IsZero() && flags.reason == "" {
				return errors.New("--enrolled-at was given with no --reason")
			}
			req := networkengine.StreamlineJoinRequest{StructureID: flags.streamlineID, UserID: userID, SponsorID: sponsorID, EnrolledAt: at,
				Actor: actor, Reason: flags.reason}
			if cmd.Flags().Changed("stream-id") {
				req.StreamID = &streamID
			}
			out, warn := cmd.OutOrStdout(), cmd.ErrOrStderr()
			return runStructureCommand(cmd, resolve, announceRequest(open, warn, actor.RequestID), func(ctx context.Context, deps *streamlineDeps) error {
				res, err := writer(deps).Join(ctx, req)
				err = adviseNewRequest(err)
				reported := reportWrite(ctx, streamlineKind, out, warn, annotateWrite(res, deps.timeouts), err)
				if err == nil && res.AlreadySaved {
					printSavedEnrollment(ctx, out, warn, deps, res.EventID)
				}
				return reported
			})
		},
	}
	flags.add(cmd, "Streamline to change", "Why the change is made. The event records it. Required with --enrolled-at")
	cmd.Flags().StringVar(&userID, "user-id", "", "Person to add (UUID)")
	cmd.Flags().StringVar(&sponsorID, "sponsor-id", "", "The person's sponsor (UUID). Leave it out only for the first person")
	cmd.Flags().Uint32Var(&streamID, "stream-id", 0, "Stream to join, when the streamline's settings let a request choose")
	cmd.Flags().StringVar(&enrolledAt, "enrolled-at", "", "Enrollment time, RFC 3339 (default now, in UTC). A fraction of a second is dropped. Needs --reason")
	_ = cmd.MarkFlagRequired("user-id")
	return cmd
}

// adviseNewRequest adds what to do to an error that says the request ID already
// has a stored refusal, and returns any other error as it is.
func adviseNewRequest(err error) error {
	var unrecorded *networkengine.RefusalNotRecordedError
	if errors.As(err, &unrecorded) && unrecorded.Stored != nil {
		return fmt.Errorf("%w. For a different join, leave out --request-id", err)
	}
	return err
}

// printSavedEnrollment prints the enrollment time that a saved join records.
func printSavedEnrollment(ctx context.Context, out, warn io.Writer, deps *streamlineDeps, eventID string) {
	at, err := savedEnrollment(ctx, deps.events, eventID)
	if err != nil {
		_, _ = fmt.Fprintf(warn, "warning: reading the saved enrollment time returned: %s\n", deps.timeouts.annotate(err))
		return
	}
	_, _ = fmt.Fprintf(out, "saved enrollment time: %s\n", at.Format(time.RFC3339))
}

// savedEnrollment returns the enrollment time a join event records.
func savedEnrollment(ctx context.Context, events platform.EventStore, eventID string) (time.Time, error) {
	event, err := events.ReadEvent(ctx, eventID)
	if err != nil {
		return time.Time{}, err
	}
	if event == nil {
		return time.Time{}, fmt.Errorf("no event has the ID %s", eventID)
	}
	var join networkengine.StreamlineChangedPayload
	if err := json.Unmarshal(event.Payload, &join); err != nil {
		return time.Time{}, fmt.Errorf("event %s: %w", eventID, err)
	}
	if join.ChangedAt.IsZero() {
		return time.Time{}, fmt.Errorf("event %s records no time", eventID)
	}
	return join.ChangedAt.UTC(), nil
}

func newStreamlineRemoveCmd(resolve flagResolver, open streamlineOpener, writer streamlineWriterFor) *cobra.Command {
	var flags changeFlags
	var userID string

	cmd := &cobra.Command{
		Use:   "remove",
		Short: "Take a person out of a streamline",
		Long: "Takes a person out of every stream they sit in. A stream they leave empty is closed. " +
			"The other streams they own lose their owner, and a frozen one is unfrozen. The people they sponsored get the leaver's own sponsor, when there is one.\n\n" +
			"--reason is required, and the event records it. " +
			streamlineAdminHelp + streamlineRequestHelp + streamlineExitHelp,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			actor, err := flags.actor(cmd, networkengine.PermissionStreamlineRemove)
			if err != nil {
				return err
			}
			return runStreamlineChange(cmd, resolve, open, writer, actor, func(ctx context.Context, w streamlineWriter) (networkengine.WriteResult, error) {
				return w.Remove(ctx, networkengine.StreamlineRemoveRequest{
					StructureID: flags.streamlineID, UserID: userID, Actor: actor, Reason: flags.reason})
			})
		},
	}
	flags.add(cmd, "Streamline to change", "Why the person is removed. The event records it")
	cmd.Flags().StringVar(&userID, "user-id", "", "Person to remove (UUID)")
	_ = cmd.MarkFlagRequired("user-id")
	_ = cmd.MarkFlagRequired("reason")
	return cmd
}

func newStreamlineSetAllowanceCmd(resolve flagResolver, open streamlineOpener, writer streamlineWriterFor) *cobra.Command {
	var flags changeFlags
	var userID string
	var total uint32

	cmd := &cobra.Command{
		Use:   "set-allowance",
		Short: "Set how many streams a person has",
		Long: "Changes how many streams a person has, toward --total. The streams they sit in are counted, except those they own that are frozen. " +
			"A higher total unfreezes their own frozen streams, oldest first, and then opens new ones. " +
			"A lower total freezes the newest streams they own when the streamline's freeze_on_demotion is freeze_owner. " +
			"It freezes no stream that someone else owns, so the person can stay above --total. " +
			"With any other freeze_on_demotion, a lower total changes nothing.\n\n" +
			"When nothing has to change, the command appends nothing, says so and exits 0.\n\n" +
			streamlineAdminHelp + streamlineRerunHelp +
			"Before you do, check the person's streams, and which are frozen, with mlmforge streamline show. " +
			"A run that saved no change did not use up its request ID, so running it again can undo a change that was made since. " +
			streamlineRepeatHelp + streamlineExitHelp,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			actor, err := flags.actor(cmd, networkengine.PermissionStreamlineSetAllowance)
			if err != nil {
				return err
			}
			return runStreamlineChange(cmd, resolve, open, writer, actor, func(ctx context.Context, w streamlineWriter) (networkengine.WriteResult, error) {
				return w.SetAllowance(ctx, networkengine.StreamlineAllowanceRequest{
					StructureID: flags.streamlineID, UserID: userID, Total: total, Actor: actor, Reason: flags.reason})
			})
		},
	}
	flags.add(cmd, "Streamline to change", "Why the change is made. The event records it")
	cmd.Flags().StringVar(&userID, "user-id", "", "Person to change (UUID)")
	cmd.Flags().Uint32Var(&total, "total", 0, "Number of streams to move the person toward")
	_ = cmd.MarkFlagRequired("user-id")
	_ = cmd.MarkFlagRequired("total")
	return cmd
}
