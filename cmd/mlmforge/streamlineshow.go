package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/spf13/cobra"
)

func newStreamlineShowCmd(resolve flagResolver, open streamlineOpener) *cobra.Command {
	var id, userID string
	var streamID uint32

	cmd := &cobra.Command{
		Use:   "show",
		Short: "Show a saved streamline, or one person or stream in it",
		Long: "Shows a streamline's settings and its open streams. Each stream is shown with its owner, whether it is frozen, " +
			"and how many people sit in it. A person can sit in more than one stream, so the streams' counts can add up to more than the people in the streamline.\n\n" +
			"With --user-id, it shows that person's sponsor, the streams they sit in, and the streams they own.\n\n" +
			"With --stream-id, it shows that stream's people from the top down, one on each line with their sponsor. It cannot be given together with --user-id.\n\n" +
			"It reads the stored rows and prints the streamline version it read. " +
			"When the saved events end at another version, it prints a note that says so.\n\n" +
			"It writes nothing and starts no engine worker, so it needs no --worker. " +
			"Exits 0 when it showed what was asked for, including when the stored rows are behind. " +
			"Exits 1 on any failure, including a streamline that does not exist, a person who is not in it and a stream that it does not have open.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			onePerson, oneStream := cmd.Flags().Changed("user-id"), cmd.Flags().Changed("stream-id")
			if onePerson && oneStream {
				return errors.New("--user-id and --stream-id were both given; give one of them")
			}
			if err := checkIDFlags(cmd); err != nil {
				return err
			}
			return runStructureCommand(cmd, resolve, open, func(ctx context.Context, deps *streamlineDeps) error {
				found, err := networkengine.LookUpStreamline(ctx, deps.events, deps.store, id)
				if err != nil {
					return err
				}
				if oneStream {
					stream, people, err := found.Stream(streamID)
					if err != nil {
						return err
					}
					return printStream(cmd.OutOrStdout(), found, stream, people)
				}
				if !onePerson {
					return printStreamline(cmd.OutOrStdout(), found)
				}
				place, err := found.Place(userID)
				if err != nil {
					return err
				}
				return printStreamlinePlace(cmd.OutOrStdout(), found, place)
			})
		},
	}
	addStreamlineFlag(cmd, &id, "Streamline to read")
	cmd.Flags().StringVar(&userID, "user-id", "", "Show only this person (UUID)")
	cmd.Flags().Uint32Var(&streamID, "stream-id", 0, "Show only this stream, with its people in order")
	return cmd
}

// streamlineHead returns the lines that name a streamline and the version read.
func streamlineHead(s networkengine.StoredStreamline) string {
	head := fmt.Sprintf("streamline: %s\nstreamline version: %d\n", s.StructureID, s.Versions.Stored)
	if note := s.Versions.Note(); note != "" {
		head += "note: " + note + "\n"
	}
	return head
}

// printStreamline writes a streamline's settings and open streams to out.
func printStreamline(out io.Writer, s networkengine.StoredStreamline) error {
	var b strings.Builder
	b.WriteString(streamlineHead(s))
	if s.Rows == nil {
		b.WriteString("stored rows: none\n")
	} else {
		set := s.Rows.Settings
		fmt.Fprintf(&b, "assignment_mode: %s\nper_enrollment_choice: %t\nfreeze_on_demotion: %s\n",
			set.AssignmentMode, set.EnrollmentStreamChoice, set.FreezeOnDemotion)
		fmt.Fprintf(&b, "people: %d\nopen streams: %d\n", len(s.Rows.Members), len(s.Rows.Streams))
		for _, stream := range s.Rows.Streams {
			fmt.Fprintf(&b, "\nstream: %d\n%s", stream.ID, streamFacts(stream))
		}
	}
	_, err := io.WriteString(out, b.String())
	return err
}

// streamFacts returns the lines that say who owns a stream, whether it is
// frozen, and how many people sit in it.
func streamFacts(stream networkengine.StreamState) string {
	return fmt.Sprintf("owner: %s\nfrozen: %s\npeople: %d\n", orNone(stream.OwnerID), yesNo(stream.Frozen), len(stream.People))
}

// printStream writes one stream and its people to out.
func printStream(out io.Writer, s networkengine.StoredStreamline, stream networkengine.StreamState, people []networkengine.StreamlineMember) error {
	var b strings.Builder
	fmt.Fprintf(&b, "stream: %d\n%s%s", stream.ID, streamlineHead(s), streamFacts(stream))
	for _, person := range people {
		fmt.Fprintf(&b, "person: %s, sponsor: %s\n", person.UserID, orNone(person.SponsorID))
	}
	_, err := io.WriteString(out, b.String())
	return err
}

// printStreamlinePlace writes where one person is to out.
func printStreamlinePlace(out io.Writer, s networkengine.StoredStreamline, p networkengine.StreamlinePlace) error {
	_, err := fmt.Fprintf(out, "person: %s\n%ssponsor: %s\nsits in streams: %s\nowns streams: %s\n",
		p.UserID, streamlineHead(s), orNone(p.SponsorID), streamList(p.SitsIn), streamList(p.Owns))
	return err
}

// streamList returns ids on one line, or "none".
func streamList(ids []uint32) string {
	if len(ids) == 0 {
		return "none"
	}
	return strings.Trim(strings.ReplaceAll(fmt.Sprint(ids), " ", ", "), "[]")
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
