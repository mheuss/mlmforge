package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/spf13/cobra"
)

// linksUnconfirmed is the help text on a save whose outcome the command did not see.
const linksUnconfirmed = "If the connection is lost during the save, the link may be saved even though the command failed. " +
	"If the command's output pipe is closed, a signal can end the command after the link is saved. Check with mlmforge links history."

// newLinksCmd builds the links command group.
func newLinksCmd() *cobra.Command {
	linksCmd := &cobra.Command{
		Use:   "links",
		Short: "Which saved structure each plan structure pays on",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	dbURL := linksCmd.PersistentFlags().String(dbURLFlag, "", "PostgreSQL connection URL (or set DATABASE_URL env var)")
	linksCmd.AddCommand(newLinksCreateCmd(dbURL), newLinksReplaceCmd(dbURL), newLinksListCmd(dbURL), newLinksHistoryCmd(dbURL))
	return linksCmd
}

// linkFlags are the flags that ask for a link.
type linkFlags struct {
	plan, planStructureID, savedID, adminID, reason string
}

// add adds the flags to cmd and marks each one required.
func (f *linkFlags) add(cmd *cobra.Command) {
	addPlanFlag(cmd, &f.plan)
	addPlanStructureFlag(cmd, &f.planStructureID)
	cmd.Flags().StringVar(&f.savedID, "saved-id", "", "Saved tree, streamline or board plan to pay on (UUID)")
	addAdminFlag(cmd, &f.adminID)
	addReasonFlag(cmd, &f.reason, "Why the link is made. The link's history records it")
	_ = cmd.MarkFlagRequired("saved-id")
	_ = cmd.MarkFlagRequired("reason")
}

// request checks the flags against the plan file. It returns the request and the
// plan structure that the request names.
func (f *linkFlags) request(cmd *cobra.Command, permission string) (networkengine.LinkRequest, config.StructureConfig, error) {
	fail := func(err error) (networkengine.LinkRequest, config.StructureConfig, error) {
		return networkengine.LinkRequest{}, config.StructureConfig{}, err
	}
	if err := checkReasonFlag(cmd, f.reason); err != nil {
		return fail(err)
	}
	if _, err := uuidFlag("admin-id", f.adminID); err != nil {
		return fail(err)
	}
	saved, err := uuidFlag("saved-id", f.savedID)
	if err != nil {
		return fail(err)
	}
	plan, err := readPlan(f.plan, cmd.ErrOrStderr())
	if err != nil {
		return fail(err)
	}
	i := slices.IndexFunc(plan.Structures, func(s config.StructureConfig) bool { return strings.EqualFold(string(s.ID), f.planStructureID) })
	if i < 0 {
		return fail(fmt.Errorf("plan %q has no structure with the ID %q", plan.Name, f.planStructureID))
	}
	s := plan.Structures[i]
	return networkengine.LinkRequest{PlanID: s.ID, PlanType: s.Type, SavedID: saved, Actor: adminActor(f.adminID, permission), Reason: f.reason}, s, nil
}

func newLinksCreateCmd(dbURL *string) *cobra.Command {
	var flags linkFlags

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Make a plan structure's first link",
		Long: "Links a structure of a pay plan to the saved tree, streamline or board plan it pays on. " +
			"The link records the admin, as unverified, and the reason. Several plan structures can link to one saved structure.\n\n" +
			"The plan structure is named by its ID, never by its name. " +
			"The command refuses a saved ID that does not exist, and a saved structure of a kind that the plan structure's type cannot use.\n\n" +
			"If the plan structure already has this link, the command saves nothing and says so. " +
			"If it is linked to another saved structure, the command refuses. Use mlmforge links replace.\n\n" +
			sessionTimeoutsHelp +
			"Exits 0 when it made the link or the link was already there. Exits 1 on any failure. " + linksUnconfirmed,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			req, s, err := flags.request(cmd, networkengine.PermissionLinkCreate)
			if err != nil {
				return err
			}
			return withLinker(cmd.Context(), *dbURL, func(linker *networkengine.StructureLinker) error {
				link, err := linker.Link(cmd.Context(), req)
				if err != nil {
					return err
				}
				// The link is saved by now, so a failed print must not say otherwise.
				_, _ = io.WriteString(cmd.OutOrStdout(), createdText(s, link, req.Actor.RequestID))
				return nil
			})
		},
	}
	flags.add(cmd)
	return cmd
}

func newLinksReplaceCmd(dbURL *string) *cobra.Command {
	var flags linkFlags
	var current string

	cmd := &cobra.Command{
		Use:   "replace",
		Short: "Point a linked plan structure at another saved structure",
		Long: "Ends a plan structure's active link and makes a new one, or does neither. " +
			"The new link records the admin, as unverified, and the reason. The old link stays in the history.\n\n" +
			"--current-saved-id names the saved structure that the active link should name. " +
			"If the active link names another one, the command refuses and prints it. " +
			"A repeat of a replacement that was saved is refused this way too, while the link it made is active.\n\n" +
			"The command refuses the same saved structures as mlmforge links create.\n\n" +
			"The new link applies to the first commission run of a period. " +
			"A run made again for a period does not change to the new saved structure unless its caller accepts the change.\n\n" +
			sessionTimeoutsHelp +
			"Exits 0 when it replaced the link. Exits 1 on any failure. " + linksUnconfirmed,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			expected, err := uuidFlag("current-saved-id", current)
			if err != nil {
				return err
			}
			req, s, err := flags.request(cmd, networkengine.PermissionLinkReplace)
			if err != nil {
				return err
			}
			return withLinker(cmd.Context(), *dbURL, func(linker *networkengine.StructureLinker) error {
				link, err := linker.ReplaceLink(cmd.Context(), req, expected)
				if err != nil {
					return err
				}
				// The link is saved by now, so a failed print must not say otherwise.
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "replaced the link of plan structure %s to saved structure %s\nit now links to saved structure %s (%s)\n",
					structureText(s), expected, link.SavedID, link.SavedKind)
				return nil
			})
		},
	}
	flags.add(cmd)
	cmd.Flags().StringVar(&current, "current-saved-id", "", "Saved structure that the active link names now (UUID)")
	_ = cmd.MarkFlagRequired("current-saved-id")
	return cmd
}

func newLinksListCmd(dbURL *string) *cobra.Command {
	var path string

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List a plan's structures and what each one links to",
		Long: "Lists every structure of a pay plan, in plan order, with the saved tree, streamline or board plan it links to. " +
			"A structure with no link, or whose saved structure is of a kind its type cannot use, shows the problem instead. " +
			"The first commission run of a period needs every structure to have a usable link.\n\n" +
			sessionTimeoutsHelp +
			"It writes nothing. Exits 0 when it printed the list, including when some structures have no link. Exits 1 on any failure.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			plan, err := readPlan(path, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			return withPool(cmd.Context(), *dbURL, func(pool *pgxpool.Pool) error {
				found, err := networkengine.NewStructureResolver(networkengine.NewPostgresStructureLinkStore(pool)).Resolve(cmd.Context(), plan)
				if err != nil {
					return err
				}
				return printPlanLinks(cmd.OutOrStdout(), plan, found)
			})
		},
	}
	addPlanFlag(cmd, &path)
	return cmd
}

func newLinksHistoryCmd(dbURL *string) *cobra.Command {
	var id string

	cmd := &cobra.Command{
		Use:   "history",
		Short: "Show every link a plan structure has had",
		Long: "Shows every link of one plan structure, oldest first, with who made it and why. " +
			"An ended link also shows who replaced it and why.\n\n" +
			"An admin is marked as unverified, because no command checks who runs it.\n\n" +
			"The command reads no plan. It shows the links stored under the ID, even when no plan has that ID now.\n\n" +
			sessionTimeoutsHelp +
			"It writes nothing. Exits 0 when it printed the history, including an empty one. Exits 1 on any failure.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			parsed, err := uuidFlag("plan-structure-id", id)
			if err != nil {
				return err
			}
			return withPool(cmd.Context(), *dbURL, func(pool *pgxpool.Pool) error {
				links, err := networkengine.NewPostgresStructureLinkStore(pool).LinkHistory(cmd.Context(), config.PlanStructureID(parsed.String()))
				if err != nil {
					return err
				}
				return printLinkHistory(cmd.OutOrStdout(), parsed.String(), links)
			})
		},
	}
	addPlanStructureFlag(cmd, &id)
	return cmd
}

// addPlanFlag adds the required --plan flag to cmd.
func addPlanFlag(cmd *cobra.Command, path *string) {
	cmd.Flags().StringVar(path, "plan", "", "Pay plan file (YAML)")
	markFlag(cmd.Flags(), "plan", fileFlag)
	_ = cmd.MarkFlagRequired("plan")
}

// addPlanStructureFlag adds the required --plan-structure-id flag to cmd.
func addPlanStructureFlag(cmd *cobra.Command, id *string) {
	cmd.Flags().StringVar(id, "plan-structure-id", "", "The structure's id in the pay plan (UUID)")
	_ = cmd.MarkFlagRequired("plan-structure-id")
}

// uuidFlag returns the UUID given to a flag.
func uuidFlag(name, value string) (uuid.UUID, error) {
	id, err := uuid.Parse(value)
	// Parse also takes other forms, and does not check every character of them.
	if err != nil || !strings.EqualFold(id.String(), value) {
		return uuid.Nil, fmt.Errorf("--%s %q is not a UUID", name, value)
	}
	if id == uuid.Nil {
		return uuid.Nil, fmt.Errorf("--%s %q is all zeros", name, value)
	}
	return id, nil
}

// readPlan reads and checks a pay plan file. If it accepts the plan, it
// writes the plan's warnings to warn.
func readPlan(path string, warn io.Writer) (*config.CompensationPlan, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the plan: %s", escaped(err.Error()))
	}
	pipeline, err := config.NewEmbeddedPipeline()
	if err != nil {
		return nil, err
	}
	plan, problems, err := pipeline.Load(data)
	if err != nil {
		return nil, fmt.Errorf("read plan %q: %s", path, escaped(err.Error()))
	}
	if plan != nil {
		for _, p := range problems {
			if p.Severity == config.SeverityWarning {
				_, _ = fmt.Fprintf(warn, "warning: %s\n", problemText(p))
			}
		}
		return plan, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "plan %q has errors:", path)
	for _, p := range problems {
		if p.Severity == config.SeverityError {
			fmt.Fprintf(&b, "\n  %s", problemText(p))
		}
	}
	return nil, errors.New(b.String())
}

// problemText returns a plan problem as one line.
func problemText(p config.ValidationError) string {
	return escaped(orText(p.Path, "/")) + ": " + escaped(p.Message)
}

// escaped returns text with each character that does not print written as an
// escape. The text keeps its own quotes, and stays on one line.
func escaped(text string) string {
	var b strings.Builder
	for _, r := range text {
		if strconv.IsPrint(r) {
			b.WriteRune(r)
		} else {
			b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
		}
	}
	return b.String()
}

// withLinker runs use with a linker over the database that dbURL or the
// environment names.
func withLinker(ctx context.Context, dbURL string, use func(linker *networkengine.StructureLinker) error) error {
	return withPool(ctx, dbURL, func(pool *pgxpool.Pool) error {
		return use(networkengine.NewStructureLinker(networkengine.NewPostgresStructureLinkStore(pool), platform.NewPostgresEventStore(pool)))
	})
}

// structureText names a plan structure in a message.
func structureText(s config.StructureConfig) string {
	return fmt.Sprintf("%s (%q, %s)", s.ID, s.Name, s.Type)
}

// createdText says what create did. requestID is the ID of this run's request.
func createdText(s config.StructureConfig, link networkengine.StructureLink, requestID string) string {
	if link.Actor.RequestID == requestID {
		return fmt.Sprintf("linked plan structure %s to saved structure %s (%s)\n", structureText(s), link.SavedID, link.SavedKind)
	}
	return fmt.Sprintf("plan structure %s was already linked to saved structure %s (%s)\nlinked: %s\n"+
		"Nothing was saved. The admin ID and reason of this command were not recorded.\n",
		structureText(s), link.SavedID, link.SavedKind, madeText(link))
}

// madeText says when a link was made, who asked for it and why.
func madeText(link networkengine.StructureLink) string {
	return fmt.Sprintf("%s, by %s, reason %q", link.LinkedAt.Format(time.RFC3339), actorText(link.Actor), link.Reason)
}

// printPlanLinks writes each structure of plan and what it links to.
func printPlanLinks(out io.Writer, plan *config.CompensationPlan, found networkengine.PlanResolution) error {
	problems := map[config.PlanStructureID]string{}
	for _, u := range found.Unresolved() {
		problems[u.PlanID] = u.Reason
	}
	var b strings.Builder
	fmt.Fprintf(&b, "plan: %s, version %d\nstructures: %d\nwithout a usable link: %d\n",
		printable(plan.Name), plan.Version, len(plan.Structures), len(problems))
	for _, s := range plan.Structures {
		fmt.Fprintf(&b, "\nplan structure: %s\nname: %s\ntype: %s\n", s.ID, printable(s.Name), s.Type)
		if link, ok := found.Linked().Get(s.ID); ok {
			fmt.Fprintf(&b, "saved structure: %s (%s)\n", link.SavedID, link.SavedKind)
		} else {
			fmt.Fprintf(&b, "problem: %s\n", problems[s.ID])
		}
	}
	_, err := io.WriteString(out, b.String())
	return err
}

// printLinkHistory writes a plan structure's links, which are oldest first.
func printLinkHistory(out io.Writer, id string, links []networkengine.StructureLink) error {
	var b strings.Builder
	fmt.Fprintf(&b, "plan structure: %s\nlinks: %d\n", id, len(links))
	for i, link := range links {
		fmt.Fprintf(&b, "\nsaved structure: %s (%s)\nlinked: %s\n", link.SavedID, link.SavedKind, madeText(link))
		if link.EndedAt == nil {
			b.WriteString("state: active\n")
			continue
		}
		fmt.Fprintf(&b, "state: ended %s\n", link.EndedAt.Format(time.RFC3339))
		if i+1 < len(links) {
			next := links[i+1]
			fmt.Fprintf(&b, "replaced by: %s, reason %q\n", actorText(next.Actor), next.Reason)
		}
	}
	_, err := io.WriteString(out, b.String())
	return err
}
