package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/dec"
)

// parityTurn is what one side answered to a request, and what it held afterwards.
type parityTurn struct {
	code    RefusalCode
	changed bool
	state   *StreamlineState
	pay     CommissionCalculationResultDTO
}

// turnDifference says how the subject's turn differs from the oracle's, or returns "".
func turnDifference(oracle, subject parityTurn) string {
	switch {
	case oracle.code != subject.code:
		return fmt.Sprintf("code: oracle %q, subject %q", oracle.code, subject.code)
	case oracle.changed != subject.changed:
		return fmt.Sprintf("changed: oracle %t, subject %t", oracle.changed, subject.changed)
	case !reflect.DeepEqual(oracle.state, subject.state):
		return fmt.Sprintf("structure:\noracle  %s\nsubject %s", inJSON(oracle.state), inJSON(subject.state))
	case !reflect.DeepEqual(oracle.pay, subject.pay):
		return fmt.Sprintf("pay:\noracle  %s\nsubject %s", inJSON(oracle.pay), inJSON(subject.pay))
	}
	return ""
}

func inJSON(v any) string {
	out, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(out)
}

// oracleCodes gives the old ops' error codes the refusal codes the policy answers with.
var oracleCodes = map[string]RefusalCode{
	"MEMBER_ALREADY_EXISTS":     RefusalPersonAlreadyInStreamline,
	"MEMBER_NOT_FOUND":          RefusalPersonNotInStreamline,
	"SPONSOR_NOT_FOUND":         RefusalSponsorNotInStreamline,
	"STREAM_CHOICE_NOT_ALLOWED": RefusalStreamChoiceNotAllowed,
	"STREAM_NOT_FOUND":          RefusalStreamNotFound,
	"STREAM_FROZEN":             RefusalStreamFrozenForSponsor,
	"SPONSOR_NOT_IN_STREAM":     RefusalSponsorNotInStream,
	"NO_STREAMS_AVAILABLE":      RefusalNoStreamAvailable,
	"STREAM_IDS_EXHAUSTED":      RefusalStreamIDsExhausted,
	"NIL_USER_ID":               RefusalInvalidRequest,
}

// oracleCode returns the refusal code for an old op's error, or an error when it has none.
func oracleCode(err error) (RefusalCode, error) {
	var engine *EngineError
	if err == nil {
		return "", nil
	}
	if errors.As(err, &engine) {
		if code, ok := oracleCodes[engine.Code]; ok {
			return code, nil
		}
		if engine.Code == "INVALID_PARAMS" && strings.Contains(engine.Message, "65536") {
			return RefusalAllowanceAboveLimit, nil
		}
	}
	return "", fmt.Errorf("the oracle failed: %w", err)
}

// parityRun runs one history on the old ops and on the policy.
type parityRun struct {
	settings    StreamlineSettings
	oracle      *EngineClient
	subject     *plannedHistory
	startWorker func() (*EngineClient, error)
	started     bool // whether the structure has ever held a person
	people      []string
	left        map[string]bool
	reached     *reachedSituations
}

// step runs r on both sides, and returns how they differ, or "".
func (p *parityRun) step(r historyRequest) (string, error) {
	before, err := p.subject.engine.GetStreamline(context.Background(), historyStructure)
	if err != nil {
		return "", err
	}
	if !p.started {
		if d, err := p.startOracle(before, r.at); d != "" || err != nil {
			return d, err
		}
	}
	person, err := p.subject.person(r)
	if err != nil {
		return "", err
	}
	oracle, d, err := p.oracleTurn(before, r)
	if d != "" || err != nil {
		return d, err
	}
	steps, refused := p.subject.run(r)
	subject := parityTurn{changed: len(steps) > 0}
	if subject.code, err = codeOf(refused); err != nil {
		return "", err
	}
	if subject.state, subject.pay, err = p.read(p.subject.engine); err != nil {
		return "", err
	}
	if d := turnDifference(oracle, subject); d != "" {
		return d, nil
	}
	if subject.code != "" {
		p.reached.add(string(subject.code))
		if r.op == historyJoin && len(before.Streams) == 0 && r.stream != nil {
			p.reached.add(firstJoinChose(r.sponsor != "", subject.code))
		}
		return "", nil
	}
	p.reached.add(situationsOf(p.settings, before, p.left, r, person, steps)...)
	if len(subject.pay.Earnings) > 0 {
		p.reached.add(parityPaid)
	}
	p.started = true
	if r.op == historyRemove {
		p.left[r.user] = true
	}
	return "", nil
}

// firstJoinChose names the case of a refused first join that chooses a stream.
func firstJoinChose(namesSponsor bool, code RefusalCode) string {
	return fmt.Sprintf("a first join chooses a stream, names a sponsor: %t, gets %s", namesSponsor, code)
}

// startOracle creates the oracle's structure with the given time. It says how
// either side differs from a structure nobody has joined.
func (p *parityRun) startOracle(subject *StreamlineState, at int64) (string, error) {
	ctx := context.Background()
	if _, err := p.oracle.DropStructure(ctx, historyStructure); err != nil {
		return "", err
	}
	if err := p.oracle.CreateStreamline(ctx, historyStructure, p.settings.AssignmentMode, p.settings.EnrollmentStreamChoice, p.settings.FreezeOnDemotion, at); err != nil {
		return "", err
	}
	oracle, err := p.oracle.GetStreamline(ctx, historyStructure)
	if err != nil {
		return "", err
	}
	return unjoinedDifference(oracle, subject, at), nil
}

// unjoinedDifference says how either side differs from a structure nobody has
// joined, or returns "".
func unjoinedDifference(oracle, subject *StreamlineState, at int64) string {
	if want := unjoinedOracle(at); !reflect.DeepEqual(want, oracle) {
		return fmt.Sprintf("the oracle before the first join is %s, want %s", inJSON(oracle), inJSON(want))
	}
	if want := unjoinedSubject(); !reflect.DeepEqual(want, subject) {
		return fmt.Sprintf("the subject before the first join is %s, want %s", inJSON(subject), inJSON(want))
	}
	return ""
}

// unjoinedOracle is the structure expected from the oracle before the first join.
func unjoinedOracle(createdAt int64) *StreamlineState {
	return &StreamlineState{NextStreamID: 2, Streams: []StreamState{{ID: 1, CreatedAt: createdAt, People: []StreamPerson{}}}, Sponsors: []StreamlineSponsor{}}
}

// unjoinedSubject is the structure expected from the subject before the first join.
func unjoinedSubject() *StreamlineState {
	return &StreamlineState{NextStreamID: 1, Streams: []StreamState{}, Sponsors: []StreamlineSponsor{}}
}

// oracleTurn runs r with the old ops, and answers as the policy has to. before is
// the subject's structure. The text says how the oracle broke an exact expectation.
func (p *parityRun) oracleTurn(before *StreamlineState, r historyRequest) (parityTurn, string, error) {
	ctx := context.Background()
	held, err := p.oracle.GetStreamline(ctx, historyStructure)
	if err != nil {
		return parityTurn{}, "", err
	}
	var code RefusalCode
	var d string
	switch r.op {
	case historyJoin:
		code, d, err = p.oracleJoin(before, r)
	case historyRemove:
		_, err = p.oracle.StreamlineRemoveMember(ctx, historyStructure, r.user, r.at)
		code, err = oracleCode(err)
	case historyAllow:
		code, d, err = p.oracleAllow(before, r)
	}
	if d != "" || err != nil {
		return parityTurn{}, d, err
	}
	turn := parityTurn{code: code}
	if turn.state, turn.pay, err = p.read(p.oracle); err != nil {
		return parityTurn{}, "", err
	}
	turn.changed = !reflect.DeepEqual(held, turn.state)
	if !p.started && code != "" {
		if want := unjoinedOracle(r.at); !reflect.DeepEqual(want, turn.state) {
			return parityTurn{}, fmt.Sprintf("the oracle after a refusal with nobody in it is %s, want %s", inJSON(turn.state), inJSON(want)), nil
		}
		turn.state = unjoinedSubject()
	}
	return turn, "", nil
}

// oracleJoin runs a join with the old op.
func (p *parityRun) oracleJoin(before *StreamlineState, r historyRequest) (RefusalCode, string, error) {
	ctx := context.Background()
	req := StreamlineAddMemberRequest{UserID: r.user, SponsorID: r.sponsor, Timestamp: r.at, StreamIDOverride: r.stream}
	if r.sponsor == "" {
		req.SponsorID = absentSponsor
	}
	empty := len(before.Streams) == 0
	var kept *SnapshotResultDTO
	if empty && (r.sponsor != "" || r.stream != nil) {
		var err error
		if kept, err = p.oracle.TakeSnapshot(ctx, historyStructure); err != nil {
			return "", "", err
		}
	}
	_, err := p.oracle.StreamlineAddMember(ctx, historyStructure, req)
	code, err := oracleCode(err)
	switch {
	case err != nil:
		return "", "", err
	case kept != nil:
		if code != "" {
			return "", fmt.Sprintf("the oracle refused a first join that names a sponsor or a stream with %q, want it accepted", code), nil
		}
		if _, err := p.oracle.DropStructure(ctx, historyStructure); err != nil {
			return "", "", err
		}
		return firstJoinRefusal(r, p.settings), "", p.oracle.RestoreSnapshot(ctx, historyStructure, kept.Format, kept.TreeType, kept.Data)
	case r.sponsor == "" && code == RefusalSponsorNotInStreamline:
		return RefusalSponsorRequired, "", nil
	case r.sponsor == "" && !empty && code == "":
		return "", "the oracle accepted a join under a sponsor who is not in it", nil
	}
	return code, "", nil
}

// firstJoinRefusal is the code a first join gets when it names a sponsor or a stream.
func firstJoinRefusal(r historyRequest, settings StreamlineSettings) RefusalCode {
	switch {
	case r.sponsor != "":
		return RefusalSponsorNotInStreamline
	case !settings.EnrollmentStreamChoice:
		return RefusalStreamChoiceNotAllowed
	}
	return RefusalStreamNotFound
}

// oracleAllow runs an allowance change with both old ops.
func (p *parityRun) oracleAllow(before *StreamlineState, r historyRequest) (RefusalCode, string, error) {
	ctx := context.Background()
	// Update goes first. Expand can open a stream, and that can change update's answer.
	_, updated := p.oracle.StreamlineUpdateAllowance(ctx, historyStructure, StreamlineUpdateAllowanceRequest{UserID: r.user, TotalAllowed: r.total, Timestamp: r.at})
	_, expanded := p.oracle.StreamlineExpandStreams(ctx, historyStructure, StreamlineExpandRequest{UserID: r.user, TotalAllowed: r.total, Timestamp: r.at})
	owns := false
	for _, s := range before.Streams {
		owns = owns || (s.OwnerID != nil && *s.OwnerID == r.user)
	}
	return allowanceAnswer(updated, expanded, owns)
}

// allowanceAnswer returns the refusal code the old ops' two answers stand for.
// The text says how they broke an exact expectation.
func allowanceAnswer(updated, expanded error, owns bool) (RefusalCode, string, error) {
	code, err := oracleCode(expanded)
	if err != nil {
		return "", "", err
	}
	if code == RefusalAllowanceAboveLimit {
		other, err := oracleCode(updated)
		if err == nil && other != code {
			return "", fmt.Sprintf("the oracle's update answered %q above the limit, want %q", other, code), nil
		}
		return code, "", err
	}
	if none := isEngineCode(updated, "NO_OWNED_STREAMS"); none != !owns {
		return "", fmt.Sprintf("the oracle's update answered %v for a person who owns a stream: %t", updated, owns), nil
	}
	if owns {
		other, err := oracleCode(updated)
		if err == nil && other != code {
			return "", fmt.Sprintf("the oracle's update answered %q and its expand %q", other, code), nil
		}
		return code, "", err
	}
	return code, "", nil
}

// read returns what engine holds, and what a period pays on it.
func (p *parityRun) read(engine *EngineClient) (*StreamlineState, CommissionCalculationResultDTO, error) {
	state, err := engine.GetStreamline(context.Background(), historyStructure)
	if err != nil {
		return nil, CommissionCalculationResultDTO{}, err
	}
	req := CalculateStreamlineRequest{Snapshots: map[string]DistributorSnapshotDTO{}, Volume: []VolumeSourceDTO{}}
	seats := seatsByPerson(state)
	for i, person := range p.people {
		// Low volume keeps some people from qualifying.
		volume := "100"
		if i%3 == 2 {
			volume = "10"
		}
		req.Snapshots[person] = DistributorSnapshotDTO{Rank: "member", PersonalVolume: dec.MustParse(volume), Status: "active", HasOrderInPeriod: true}
		if len(seats[person]) > 0 {
			req.Volume = append(req.Volume, VolumeSourceDTO{SourceID: person, CVAmount: dec.MustParse(fmt.Sprint(100 + 7*i))})
		}
	}
	structures, err := NewResolvedStructures(ResolvedStructure{
		PlanID: firstPlanID, Name: "StreamTest", SavedID: uuid.MustParse(historyStructure), SavedKind: SavedStreamline,
	})
	if err != nil {
		return nil, CommissionCalculationResultDTO{}, err
	}
	pay, err := engine.CalculateStreamline(context.Background(), structures, firstPlanID, req)
	return state, pay, err
}

// restart moves the subject to a new worker, from a snapshot or from its events alone.
func (p *parityRun) restart(fromSnapshot bool) error {
	ctx := context.Background()
	old := p.subject.engine
	engine, err := p.startWorker()
	if err != nil {
		return err
	}
	p.subject.engine, p.subject.planner.engine = engine, engine
	if fromSnapshot {
		snap, err := old.TakeSnapshot(ctx, historyStructure)
		if err != nil {
			return err
		}
		if err := engine.RestoreSnapshot(ctx, historyStructure, snap.Format, snap.TreeType, snap.Data); err != nil {
			return err
		}
		p.reached.add(parityFromSnapshot)
		return old.Stop()
	}
	if err := engine.CreateEmptyStreamline(ctx, historyStructure); err != nil {
		return err
	}
	for i := range p.subject.events {
		if err := p.subject.apply(i); err != nil {
			return err
		}
	}
	p.reached.add(parityFromSteps)
	return old.Stop()
}

// The cases of a parity run that no single request names.
const (
	parityPaid         = "somebody is paid"
	parityFromSnapshot = "the subject restarts from a snapshot"
	parityFromSteps    = "the subject restarts from its steps"
)

// newParityRun returns a run on two new workers. wrong replaces parts of the subject's policy when it is not nil.
func newParityRun(t *testing.T, settings StreamlineSettings, reached *reachedSituations, wrong func(*StreamlinePolicy)) *parityRun {
	t.Helper()
	plan := parityPlanJSON()
	require.Contains(t, plan, `"level": 3`)
	require.Contains(t, plan, `"min_personal_volume": 50.0`)
	worker := func() (*EngineClient, error) {
		engine := startWorker(t)
		return engine, engine.LoadPlan(context.Background(), json.RawMessage(plan))
	}
	oracle, err := worker()
	require.NoError(t, err)
	engine, err := worker()
	require.NoError(t, err)
	policy := streamlinePolicyFor(t, settings)
	if wrong != nil {
		wrong(&policy)
	}
	subject, err := newPlannedHistory(engine, policy)
	require.NoError(t, err)
	return &parityRun{settings: settings, oracle: oracle, subject: subject, startWorker: worker,
		people: newHistoryGenerator(0, 0).people, left: map[string]bool{}, reached: reached}
}

// reset empties both sides for another history.
func (p *parityRun) reset() error {
	ctx := context.Background()
	if _, err := p.oracle.DropStructure(ctx, historyStructure); err != nil {
		return err
	}
	if _, err := p.subject.engine.DropStructure(ctx, historyStructure); err != nil {
		return err
	}
	p.started, p.left, p.subject.events = false, map[string]bool{}, nil
	return p.subject.engine.CreateEmptyStreamline(ctx, historyStructure)
}

// history runs one seeded history, and returns the first difference, or "".
func (p *parityRun) history(seed, variant uint64, requests int) (string, error) {
	g := newHistoryGenerator(seed, variant)
	for i := range requests {
		state, err := p.subject.engine.GetStreamline(context.Background(), historyStructure)
		if err != nil {
			return "", err
		}
		r := g.next(state)
		d, err := p.step(r)
		at := fmt.Sprintf("seed %d, request %d (%s)", seed, i, r)
		if err != nil {
			return "", fmt.Errorf("%s: %w", at, err)
		}
		if d != "" {
			return at + ": " + d, nil
		}
		if i < requests-1 && g.chance(3) {
			if err := p.restart(g.chance(50)); err != nil {
				return "", fmt.Errorf("restart after %s: %w", at, err)
			}
		}
	}
	return "", nil
}

// parityPlanJSON is a plan with several paid levels and a volume a person has to reach.
func parityPlanJSON() string {
	return strings.NewReplacer(
		`{ "level": 1, "min_rank": "member", "percent": 0.10 }`,
		`{ "level": 1, "min_rank": "member", "percent": 0.10 }, { "level": 2, "min_rank": "member", "percent": 0.05 }, { "level": 3, "min_rank": "member", "percent": 0.02 }`,
		`"min_personal_volume": 0.0`, `"min_personal_volume": 50.0`,
	).Replace(streamlinePlanJSON)
}
