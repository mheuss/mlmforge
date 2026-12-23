package operations

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var caseTime = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// caseID returns a UUID made from a group and a number.
func caseID(group, n int) string { return fmt.Sprintf("00000000-0000-4000-8%03d-%012d", group, n) }

func treeN(n int) string  { return caseID(1, n) }
func userN(n int) string  { return caseID(2, n) }
func eventN(n int) string { return caseID(3, n) }

var testCaseActor = CaseActor{Type: "admin", ID: caseID(4, 1), Permission: "tree.remove", RequestID: caseID(5, 1)}

var withdrawingAdmin = CaseActor{Type: "admin", ID: caseID(4, 2), Permission: CasePermissionWithdraw, RequestID: caseID(5, 2)}

// newTestCases returns a store over an empty database, and its pool.
func newTestCases(t *testing.T) (*PostgresCases, *pgxpool.Pool) {
	t.Helper()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	return NewPostgresCases(pool), pool
}

// notice returns the notice of kind that event number n gives about person 1 in tree 1.
func notice(kind CaseEntryKind, n int) CaseNotice {
	at := caseTime.Add(time.Duration(n) * time.Hour)
	out := CaseNotice{Kind: kind, TreeID: treeN(1), UserID: userN(1), Actor: &testCaseActor, Reason: fmt.Sprintf("reason %d", n),
		EventID: eventN(n), EventPosition: int64(n), EventAt: at}
	switch kind {
	case EntryTanked:
		out.SponsorID, out.EnrolledAt, out.Since = userN(8), caseTime, at.Add(-time.Minute)
	case EntryRefused:
		out.SponsorID, out.EnrolledAt, out.Since, out.Code = userN(9), caseTime.Add(time.Second), at, "SPONSOR_NOT_IN_TREE"
	}
	return out
}

// undone returns the notice event number n gives when it rejects event number rejected.
func undone(n, rejected int) CaseNotice {
	out := notice(EntryUndone, n)
	out.UserID, out.UndoneEventID = "", eventN(rejected)
	return out
}

func handleAll(t *testing.T, s *PostgresCases, notices ...CaseNotice) {
	t.Helper()
	for _, n := range notices {
		require.NoError(t, s.Handle(context.Background(), n), "%s notice of event %s", n.Kind, n.EventID)
	}
}

// openCases returns every open case.
func openCases(t *testing.T, s *PostgresCases) []Case {
	t.Helper()
	cases, err := s.ListOpen(context.Background(), CaseFilter{})
	require.NoError(t, err)
	return cases
}

// onlyOpen returns the one open case.
func onlyOpen(t *testing.T, s *PostgresCases) Case {
	t.Helper()
	cases := openCases(t, s)
	require.Len(t, cases, 1, "open cases")
	return cases[0]
}

// caseTables returns every row of the case tables as text.
func caseTables(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT row_to_json(c)::text FROM cases c
		UNION ALL SELECT row_to_json(e)::text FROM case_entries e
		UNION ALL SELECT row_to_json(v)::text FROM case_events v ORDER BY 1`)
	require.NoError(t, err)
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return out
}

// kinds returns the kind of each entry in order.
func kinds(entries []CaseEntry) []CaseEntryKind {
	var out []CaseEntryKind
	for _, e := range entries {
		out = append(out, e.Kind)
	}
	return out
}

func TestPostgresCases_ATankedNoticeOpensATankCase(t *testing.T) {
	s, _ := newTestCases(t)

	handleAll(t, s, notice(EntryTanked, 1))

	got := onlyOpen(t, s)
	want := Case{ID: got.ID, Kind: CaseTank, TreeID: treeN(1), UserID: userN(1), SponsorID: userN(8), EnrolledAt: caseTime,
		OpenedAt: caseTime.Add(59 * time.Minute), OpenedByEventID: eventN(1)}
	assert.Equal(t, want, got)
	shown, entries, err := s.Get(context.Background(), got.ID)
	require.NoError(t, err)
	assert.Equal(t, want, shown)
	assert.Equal(t, []CaseEntry{{Kind: EntryTanked, EventID: eventN(1), HappenedAt: caseTime.Add(time.Hour), SponsorID: userN(8),
		Actor: &testCaseActor, Reason: "reason 1"}}, entries)
}

func TestPostgresCases_ARefusalWithNoOpenCaseOpensARefusedPlacementCase(t *testing.T) {
	s, _ := newTestCases(t)

	handleAll(t, s, notice(EntryRefused, 1))

	got := onlyOpen(t, s)
	assert.Equal(t, Case{ID: got.ID, Kind: CaseRefusedPlacement, TreeID: treeN(1), UserID: userN(1), SponsorID: userN(9),
		EnrolledAt: caseTime.Add(time.Second), Code: "SPONSOR_NOT_IN_TREE", OpenedAt: caseTime.Add(time.Hour), OpenedByEventID: eventN(1)}, got)
}

func TestPostgresCases_ARefusalOnATankCaseChangesOnlyItsCode(t *testing.T) {
	s, _ := newTestCases(t)
	handleAll(t, s, notice(EntryTanked, 1))
	want := onlyOpen(t, s)
	refusal := notice(EntryRefused, 2)
	refusal.Code = "NO_SURVIVING_SPONSOR"

	handleAll(t, s, refusal)

	want.Code = "NO_SURVIVING_SPONSOR"
	assert.Equal(t, want, onlyOpen(t, s))
	_, entries, err := s.Get(context.Background(), want.ID)
	require.NoError(t, err)
	assert.Equal(t, []CaseEntryKind{EntryTanked, EntryRefused}, kinds(entries))
}

func TestPostgresCases_ASecondRefusalUpdatesTheSponsorDateAndCode(t *testing.T) {
	s, _ := newTestCases(t)
	handleAll(t, s, notice(EntryRefused, 1))
	want := onlyOpen(t, s)
	second := notice(EntryRefused, 2)
	second.SponsorID, second.EnrolledAt, second.Code = userN(7), caseTime.Add(-time.Hour), "OTHER"

	handleAll(t, s, second)

	want.SponsorID, want.EnrolledAt, want.Code = userN(7), caseTime.Add(-time.Hour), "OTHER"
	assert.Equal(t, want, onlyOpen(t, s))
	_, entries, err := s.Get(context.Background(), want.ID)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, userN(9), entries[0].SponsorID, "sponsor on the first history entry")
	assert.Equal(t, userN(7), entries[1].SponsorID)
}

func TestPostgresCases_PlacedAndDroppedCloseTheCaseAndNameTheEvent(t *testing.T) {
	for kind, outcome := range map[CaseEntryKind]CaseOutcome{EntryPlaced: CasePlaced, EntryDropped: CaseDropped} {
		t.Run(string(kind), func(t *testing.T) {
			s, _ := newTestCases(t)
			handleAll(t, s, notice(EntryTanked, 1))
			id := onlyOpen(t, s).ID

			handleAll(t, s, notice(kind, 2))

			assert.Empty(t, openCases(t, s))
			closed, entries, err := s.Get(context.Background(), id)
			require.NoError(t, err)
			assert.Equal(t, outcome, closed.Outcome)
			assert.Equal(t, eventN(2), closed.ClosedByEventID)
			assert.Equal(t, caseTime.Add(2*time.Hour), closed.ClosedAt)
			assert.Equal(t, []CaseEntryKind{EntryTanked, kind}, kinds(entries))
		})
	}
}

func TestPostgresCases_ANoticeWithNoCaseToChange(t *testing.T) {
	s, pool := newTestCases(t)

	handleAll(t, s, notice(EntryPlaced, 1), notice(EntryDropped, 2))
	assert.Empty(t, caseTables(t, pool), "rows after a placement and a drop")

	handleAll(t, s, undone(3, 1))
	assert.Equal(t, []string{`{"event_id":"` + eventN(1) + `","undone":true}`}, caseTables(t, pool), "rows after the placement was rejected")
}

func TestPostgresCases_UndoneReopensTheCaseTheEventClosed(t *testing.T) {
	s, _ := newTestCases(t)
	handleAll(t, s, notice(EntryTanked, 1))
	want := onlyOpen(t, s)
	handleAll(t, s, notice(EntryPlaced, 2))
	require.Empty(t, openCases(t, s))

	handleAll(t, s, undone(3, 2))

	assert.Equal(t, want, onlyOpen(t, s))
	_, entries, err := s.Get(context.Background(), want.ID)
	require.NoError(t, err)
	assert.Equal(t, []CaseEntryKind{EntryTanked, EntryPlaced, EntryUndone}, kinds(entries))
}

func TestPostgresCases_AnEventRejectedEarlierClosesNoCase(t *testing.T) {
	for _, kind := range []CaseEntryKind{EntryPlaced, EntryDropped} {
		t.Run(string(kind), func(t *testing.T) {
			s, pool := newTestCases(t)
			handleAll(t, s, notice(EntryTanked, 1), undone(3, 2))
			want := onlyOpen(t, s)
			tables := caseTables(t, pool)

			handleAll(t, s, notice(kind, 2))

			assert.Equal(t, want, onlyOpen(t, s))
			assert.Equal(t, tables, caseTables(t, pool), "the case tables after the late notice")
			handleAll(t, s, undone(3, 2), notice(kind, 2))
			assert.Equal(t, tables, caseTables(t, pool), "the case tables after both were handled again")
		})
	}
}

func TestPostgresCases_UndoneLeavesTheCaseClosedWhileANewerOneIsOpen(t *testing.T) {
	s, pool := newTestCases(t)
	ctx := context.Background()
	handleAll(t, s, notice(EntryTanked, 1))
	older := onlyOpen(t, s).ID
	handleAll(t, s, notice(EntryPlaced, 2), notice(EntryRefused, 3))
	newer := onlyOpen(t, s)
	want, _, err := s.Get(ctx, older)
	require.NoError(t, err)

	handleAll(t, s, undone(4, 2))

	assert.Equal(t, newer, onlyOpen(t, s))
	got, entries, err := s.Get(ctx, older)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.Equal(t, []CaseEntryKind{EntryTanked, EntryPlaced, EntryUndone}, kinds(entries))

	_, err = s.Withdraw(ctx, newer.ID, withdrawingAdmin, "r")
	require.NoError(t, err)
	tables := caseTables(t, pool)
	handleAll(t, s, notice(EntryTanked, 1), notice(EntryPlaced, 2), notice(EntryRefused, 3), undone(4, 2))
	assert.Equal(t, tables, caseTables(t, pool), "after every notice was handled again")
}

func TestPostgresCases_AnUnknownKindIsAnError(t *testing.T) {
	s, pool := newTestCases(t)
	for _, kind := range []CaseEntryKind{"", "moved", EntryWithdrawn} {
		require.EqualError(t, s.Handle(context.Background(), notice(kind, 1)),
			fmt.Sprintf("record the %s notice of event %s: no case takes a notice of kind %q", kind, eventN(1), kind))
	}
	assert.Empty(t, caseTables(t, pool))
}

func TestPostgresCases_ANoticeWithNoActorRecordsNone(t *testing.T) {
	s, _ := newTestCases(t)
	n := notice(EntryTanked, 1)
	n.Actor, n.Reason, n.SponsorID = nil, "", ""

	handleAll(t, s, n)

	c, entries, err := s.Get(context.Background(), onlyOpen(t, s).ID)
	require.NoError(t, err)
	assert.Empty(t, c.SponsorID)
	assert.Equal(t, []CaseEntry{{Kind: EntryTanked, EventID: eventN(1), HappenedAt: caseTime.Add(time.Hour)}}, entries)
}

func TestPostgresCases_HandlingNoticesAgainChangesNothing(t *testing.T) {
	s, pool := newTestCases(t)
	history := []CaseNotice{
		notice(EntryPlaced, 1), notice(EntryTanked, 2), notice(EntryRefused, 3), notice(EntryPlaced, 4), undone(5, 4),
		notice(EntryDropped, 6), notice(EntryRefused, 7), notice(EntryRefused, 8), notice(EntryPlaced, 9), notice(EntryDropped, 10),
		notice(EntryRefused, 11),
	}
	for i, n := range history {
		handleAll(t, s, n)
		want := caseTables(t, pool)

		handleAll(t, s, n)
		require.Equal(t, want, caseTables(t, pool), "after the %s notice of event %d was handled twice", n.Kind, i+1)
		handleAll(t, s, history[:i+1]...)
		require.Equal(t, want, caseTables(t, pool), "after the first %d notices were handled again", i+1)
	}
	_, err := s.Withdraw(context.Background(), onlyOpen(t, s).ID, withdrawingAdmin, "typed for the wrong person")
	require.NoError(t, err)
	want := caseTables(t, pool)

	handleAll(t, s, history...)

	assert.Equal(t, want, caseTables(t, pool), "the case tables after the history was handled again, following the withdrawal")
	assert.Empty(t, openCases(t, s))
}

func TestPostgresCases_EachEntryNamesThePersonOfItsCase(t *testing.T) {
	s, pool := newTestCases(t)
	ctx := context.Background()
	about := func(n CaseNotice, person int) CaseNotice {
		n.UserID = userN(person)
		return n
	}
	handleAll(t, s, about(notice(EntryTanked, 1), 1), about(notice(EntryTanked, 1), 2), about(notice(EntryTanked, 1), 3),
		about(notice(EntryPlaced, 2), 1), undone(3, 2), about(notice(EntryDropped, 4), 2), about(notice(EntryRefused, 5), 3),
		about(notice(EntryRefused, 6), 4))
	open, err := s.ListOpen(ctx, CaseFilter{OpenedByEventID: eventN(6)})
	require.NoError(t, err)
	require.Len(t, open, 1)
	_, err = s.Withdraw(ctx, open[0].ID, withdrawingAdmin, "wrong person")
	require.NoError(t, err)

	rows, err := pool.Query(ctx, `SELECT c.user_id::text || ' ' || e.user_id::text || ' ' || e.kind
		FROM case_entries e JOIN cases c ON c.id = e.case_id ORDER BY e.id`)
	require.NoError(t, err)
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])

	require.NoError(t, err)
	var want []string
	for _, e := range []struct {
		person int
		kind   CaseEntryKind
	}{{1, EntryTanked}, {2, EntryTanked}, {3, EntryTanked}, {1, EntryPlaced}, {1, EntryUndone}, {2, EntryDropped}, {3, EntryRefused},
		{4, EntryRefused}, {4, EntryWithdrawn}} {
		want = append(want, userN(e.person)+" "+userN(e.person)+" "+string(e.kind))
	}
	assert.Equal(t, want, got, "case person, entry person and kind")
}

func TestPostgresCases_ListOpen(t *testing.T) {
	s, _ := newTestCases(t)
	ctx := context.Background()
	late, early, sibling, elsewhere := notice(EntryTanked, 3), notice(EntryTanked, 2), notice(EntryTanked, 2), notice(EntryTanked, 1)
	late.UserID, late.SponsorID = userN(3), userN(2)
	early.UserID = userN(2)
	sibling.UserID, sibling.SponsorID = userN(1), userN(1)
	elsewhere.TreeID, elsewhere.UserID, elsewhere.SponsorID = treeN(2), userN(4), userN(2)
	closed := notice(EntryTanked, 4)
	closed.UserID = userN(5)
	placed := notice(EntryPlaced, 5)
	placed.UserID = userN(5)
	handleAll(t, s, late, early, sibling, elsewhere, closed, placed)
	list := func(f CaseFilter) []string {
		cases, err := s.ListOpen(ctx, f)
		require.NoError(t, err)
		var out []string
		for _, c := range cases {
			out = append(out, fmt.Sprintf("%s sponsor waiting %t", c.UserID, c.SponsorWaiting))
		}
		return out
	}
	person := func(n int, waiting bool) string { return fmt.Sprintf("%s sponsor waiting %t", userN(n), waiting) }

	assert.Equal(t, []string{person(4, false), person(1, false), person(2, false), person(3, true)}, list(CaseFilter{}))
	assert.Equal(t, []string{person(1, false), person(2, false), person(3, true)}, list(CaseFilter{TreeID: strings.ToUpper(treeN(1))}))
	assert.Equal(t, []string{person(1, false), person(2, false)}, list(CaseFilter{OpenedByEventID: eventN(2)}))
	assert.Empty(t, list(CaseFilter{TreeID: treeN(2), OpenedByEventID: eventN(2)}))

	_, err := s.ListOpen(ctx, CaseFilter{TreeID: "x"})
	require.EqualError(t, err, `list open cases: the tree ID "x" is not a UUID`)
	_, err = s.ListOpen(ctx, CaseFilter{OpenedByEventID: "x"})
	require.EqualError(t, err, `list open cases: the event ID "x" is not a UUID`)
}

func TestPostgresCases_ListOpenOrdersCasesOfOneMomentByEventPosition(t *testing.T) {
	s, _ := newTestCases(t)
	first, second := notice(EntryTanked, 1), notice(EntryTanked, 2)
	first.UserID, second.UserID = userN(2), userN(1)
	second.Since = first.Since
	handleAll(t, s, second, first)

	cases := openCases(t, s)

	require.Len(t, cases, 2)
	assert.Equal(t, []string{userN(2), userN(1)}, []string{cases[0].UserID, cases[1].UserID})
}

func TestPostgresCases_AnEntryKeepsWhetherItsActorWasVerified(t *testing.T) {
	s, _ := newTestCases(t)
	ctx := context.Background()
	actor := testCaseActor
	actor.Verified = true
	n := notice(EntryRefused, 1)
	n.Actor = &actor
	handleAll(t, s, n)
	id := onlyOpen(t, s).ID
	by := withdrawingAdmin
	by.Verified = true

	_, err := s.Withdraw(ctx, id, by, "r")

	require.NoError(t, err)
	_, entries, err := s.Get(ctx, id)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, &actor, entries[0].Actor)
	assert.Equal(t, &by, entries[1].Actor)
}

func TestPostgresCases_AWithdrawalSavesTheAdminIDInLowerCase(t *testing.T) {
	s, _ := newTestCases(t)
	ctx := context.Background()
	handleAll(t, s, notice(EntryRefused, 1))
	id := onlyOpen(t, s).ID
	by := withdrawingAdmin
	by.ID = "ABCDEF00-0000-4000-8000-000000000001"

	_, err := s.Withdraw(ctx, id, by, "r")

	require.NoError(t, err)
	_, entries, err := s.Get(ctx, id)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, strings.ToLower(by.ID), entries[1].Actor.ID)
}

func TestPostgresCases_ASponsorWhoIsPlacedNoLongerMarksTheRecruit(t *testing.T) {
	s, _ := newTestCases(t)
	sponsor, recruit, placed := notice(EntryTanked, 1), notice(EntryTanked, 1), notice(EntryPlaced, 2)
	sponsor.UserID, recruit.SponsorID, placed.UserID = userN(2), userN(2), userN(2)
	handleAll(t, s, sponsor, recruit)
	require.True(t, openCases(t, s)[0].SponsorWaiting)

	handleAll(t, s, placed)

	assert.False(t, onlyOpen(t, s).SponsorWaiting)
}

func TestPostgresCases_GetOfAnUnknownCase(t *testing.T) {
	s, _ := newTestCases(t)

	_, _, err := s.Get(context.Background(), caseID(6, 1))
	require.ErrorIs(t, err, ErrCaseNotFound)
	require.EqualError(t, err, "read case "+caseID(6, 1)+": no case has this ID")

	_, _, err = s.Get(context.Background(), "x")
	require.EqualError(t, err, `read a case: the case ID "x" is not a UUID`)
}

func TestPostgresCases_WithdrawClosesARefusedPlacementCase(t *testing.T) {
	s, pool := newTestCases(t)
	ctx := context.Background()
	handleAll(t, s, notice(EntryRefused, 1))
	want := onlyOpen(t, s)
	var before time.Time
	require.NoError(t, pool.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&before))

	got, err := s.Withdraw(ctx, strings.ToUpper(want.ID), withdrawingAdmin, "  typed for the wrong person ")

	require.NoError(t, err)
	assert.False(t, got.ClosedAt.Before(before), "closed at %s, before the withdrawal began at %s", got.ClosedAt, before)
	want.Outcome, want.ClosedAt = CaseWithdrawn, got.ClosedAt
	assert.Equal(t, want, got)
	assert.Empty(t, openCases(t, s))
	_, entries, err := s.Get(ctx, want.ID)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, CaseEntry{Kind: EntryWithdrawn, HappenedAt: got.ClosedAt, Actor: &withdrawingAdmin,
		Reason: "typed for the wrong person"}, entries[1])

	handleAll(t, s, notice(EntryRefused, 2))
	assert.NotEqual(t, want.ID, onlyOpen(t, s).ID, "the open case after a refusal that followed a withdrawal: want a new ID")
}

func TestPostgresCases_WithdrawRefusals(t *testing.T) {
	s, pool := newTestCases(t)
	ctx := context.Background()
	handleAll(t, s, notice(EntryTanked, 1))
	tank := onlyOpen(t, s).ID
	refused := notice(EntryRefused, 2)
	refused.UserID = userN(2)
	handleAll(t, s, refused)
	open := openCases(t, s)[1].ID
	other, placed := notice(EntryRefused, 3), notice(EntryPlaced, 4)
	other.UserID, placed.UserID = userN(3), userN(3)
	handleAll(t, s, other)
	closed := openCases(t, s)[2].ID
	handleAll(t, s, placed)
	before := caseTables(t, pool)
	with := func(change func(a *CaseActor)) CaseActor {
		a := withdrawingAdmin
		change(&a)
		return a
	}

	for name, tc := range map[string]struct {
		id     string
		by     CaseActor
		reason string
		want   string
	}{
		"a tank case":             {tank, withdrawingAdmin, "r", "withdraw case " + tank + ": the case is a tank case, and only a refused_placement case can be withdrawn"},
		"a closed case":           {closed, withdrawingAdmin, "r", "withdraw case " + closed + ": the case is closed as placed"},
		"an unknown case":         {caseID(6, 1), withdrawingAdmin, "r", "withdraw case " + caseID(6, 1) + ": no case has this ID"},
		"a bad case ID":           {"x", withdrawingAdmin, "r", `withdraw a case: the case ID "x" is not a UUID`},
		"no admin":                {open, with(func(a *CaseActor) { a.ID = "" }), "r", "withdraw case " + open + ": the request names no admin"},
		"no actor type":           {open, with(func(a *CaseActor) { a.Type = " " }), "r", "withdraw case " + open + ": the request names no admin"},
		"a bad admin ID":          {open, with(func(a *CaseActor) { a.ID = "bob" }), "r", "withdraw case " + open + `: the admin ID "bob" is not a UUID`},
		"a nil admin ID":          {open, with(func(a *CaseActor) { a.ID = uuid.Nil.String() }), "r", "withdraw case " + open + ": the admin ID is the nil UUID"},
		"no reason":               {open, withdrawingAdmin, "", "withdraw case " + open + ": the request gives no reason"},
		"a blank reason":          {open, withdrawingAdmin, " \t", "withdraw case " + open + ": the request gives no reason"},
		"a reason of only spaces": {open, withdrawingAdmin, "   ", "withdraw case " + open + ": the request gives no reason"},
		"a NUL in a reason":       {open, withdrawingAdmin, "a\x00b", "withdraw case " + open + `: the reason "a\x00b" holds a NUL byte`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.Withdraw(ctx, tc.id, tc.by, tc.reason)

			require.EqualError(t, err, tc.want)
			assert.Equal(t, before, caseTables(t, pool))
		})
	}
	var refusal *CaseNotWithdrawableError
	_, err := s.Withdraw(ctx, closed, withdrawingAdmin, "r")
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, CaseNotWithdrawableError{CaseID: closed, Kind: CaseRefusedPlacement, Outcome: CasePlaced}, *refusal)
	_, err = s.Withdraw(ctx, open, withdrawingAdmin, "r")
	require.NoError(t, err, "the control: withdraw the open case")
}

func TestCaseTables_RefuseRowsThatBreakTheirRules(t *testing.T) {
	const openRow = `INSERT INTO cases (id, kind, tree_id, user_id, enrolled_at, opened_at, opened_by_event_id, opened_position, closed_at, closed_by_event_id, outcome) VALUES `
	const entryRow = `INSERT INTO case_entries (case_id, user_id, kind, event_id, happened_at, actor_type, actor_id, reason) VALUES `
	id := func(group, n int) string { return "'" + caseID(group, n) + "'" }
	row := func(caseN, userN int, kind, closing string) string {
		return openRow + "(" + strings.Join([]string{id(6, caseN), "'" + kind + "'", id(1, 1), id(2, userN), "now()", "now()", id(3, 1), "1", closing}, ", ") + ")"
	}
	entry := func(caseN, userN int, kind, event, by string) string {
		return entryRow + "(" + strings.Join([]string{id(6, caseN), id(2, userN), "'" + kind + "'", event, "now()", by}, ", ") + ")"
	}
	const stillOpen, noActor = "NULL, NULL, NULL", "NULL, NULL, NULL"
	event := id(3, 1)

	for name, tc := range map[string]struct{ sql, constraint string }{
		"a second case for the person, after the first closed": {row(2, 2, "tank", stillOpen), ""},
		"a second open case for the person":                    {row(2, 1, "tank", stillOpen), "idx_cases_one_open"},
		"a closing time with no outcome":                       {row(2, 3, "tank", "now(), NULL, NULL"), "cases_closed_with_outcome"},
		"a placement with no event":                            {row(2, 3, "tank", "now(), NULL, 'placed'"), "cases_closing_event"},
		"a withdrawal with an event":                           {row(2, 3, "refused_placement", "now(), "+event+", 'withdrawn'"), "cases_closing_event"},
		"a withdrawn tank case":                                {row(2, 3, "tank", "now(), NULL, 'withdrawn'"), "cases_tank_not_withdrawn"},
		"a withdrawn refused_placement case":                   {row(2, 3, "refused_placement", "now(), NULL, 'withdrawn'"), ""},
		"an entry of another kind for the event":               {entry(1, 1, "refused", event, noActor), ""},
		"an entry for another person the event names":          {entry(1, 2, "tanked", event, noActor), ""},
		"a second entry for the event, person and kind":        {entry(1, 1, "tanked", event, noActor), "case_entries_one_per_notice"},
		"an entry with no case":                                {entry(9, 1, "placed", event, noActor), "case_entries_case_id_fkey"},
		"a notice with no event":                               {entry(1, 1, "placed", "NULL", noActor), "case_entries_event"},
		"a withdrawal that names nobody":                       {entry(1, 1, "withdrawn", "NULL", noActor), "case_entries_withdrawn_by"},
		"a withdrawal with an admin and a reason":              {entry(1, 1, "withdrawn", "NULL", "'admin', 'a', 'r'"), ""},
		"a withdrawal with a null actor type":                  {entry(1, 1, "withdrawn", "NULL", "NULL, 'a', 'r'"), "case_entries_withdrawn_by"},
		"a withdrawal with an empty actor type":                {entry(1, 1, "withdrawn", "NULL", "'', 'a', 'r'"), "case_entries_withdrawn_by"},
		"a withdrawal with a null admin":                       {entry(1, 1, "withdrawn", "NULL", "'admin', NULL, 'r'"), "case_entries_withdrawn_by"},
		"a withdrawal with an empty admin":                     {entry(1, 1, "withdrawn", "NULL", "'admin', '', 'r'"), "case_entries_withdrawn_by"},
		"a withdrawal with a null reason":                      {entry(1, 1, "withdrawn", "NULL", "'admin', 'a', NULL"), "case_entries_withdrawn_by"},
		"a withdrawal with an empty reason":                    {entry(1, 1, "withdrawn", "NULL", "'admin', 'a', ''"), "case_entries_withdrawn_by"},
	} {
		t.Run(name, func(t *testing.T) {
			_, pool := newTestCases(t)
			ctx := context.Background()
			for _, seed := range []string{row(1, 1, "tank", stillOpen), row(3, 2, "tank", "now(), "+event+", 'placed'"), entry(1, 1, "tanked", event, noActor)} {
				_, err := pool.Exec(ctx, seed)
				require.NoError(t, err)
			}

			_, err := pool.Exec(ctx, tc.sql)

			if tc.constraint == "" {
				require.NoError(t, err)
				return
			}
			var pg *pgconn.PgError
			require.ErrorAs(t, err, &pg)
			assert.Equal(t, tc.constraint, pg.ConstraintName)
		})
	}
}
