// Package networkengine wire_types.go defines DTOs that mirror the Rust engine's NDJSON wire format.
package networkengine

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/dec"
)

// EngineNode represents a tree node returned by the Rust engine.
// Mirrors the wire format of the Rust NodeResponse struct.
type EngineNode struct {
	UserID     string `json:"user_id"`
	Depth      uint32 `json:"depth"`
	EnrolledAt int64  `json:"enrolled_at"`
}

// EnginePosition represents a full position snapshot for a user.
// Mirrors the wire format of the Rust get_position response.
type EnginePosition struct {
	UserID         string         `json:"user_id"`
	ParentUserID   *string        `json:"parent_user_id"`
	SponsorUserID  *string        `json:"sponsor_user_id"`
	Position       int            `json:"position"`
	Depth          uint32         `json:"depth"`
	ChildCount     int            `json:"child_count"`
	DownlineCounts map[string]int `json:"downline_counts"`
	EnrolledAt     int64          `json:"enrolled_at"`
}

// CalculateUnilevelRequest is the input for unilevel commission calculation.
type CalculateUnilevelRequest struct {
	Snapshots map[string]DistributorSnapshotDTO `json:"snapshots"`
	Volume    []VolumeSourceDTO                 `json:"volume"`
}

// DistributorSnapshotDTO is the wire format for distributor period data.
// Matches the Rust DistributorSnapshot struct.
type DistributorSnapshotDTO struct {
	Rank             string     `json:"rank"`
	PersonalVolume   dec.Amount `json:"personal_volume"`
	Status           string     `json:"status"`
	HasOrderInPeriod bool       `json:"has_order_in_period"`
}

// VolumeSourceDTO is the wire format for a volume event.
// Matches the Rust VolumeSource struct.
type VolumeSourceDTO struct {
	SourceID string     `json:"source_id"`
	CVAmount dec.Amount `json:"cv_amount"`
}

// WalkStepDTO is one visited node in a traversal. Matches the Rust WalkStep.
type WalkStepDTO struct {
	NodeID   string `json:"node_id"`
	Outcome  string `json:"outcome"`
	Consumed bool   `json:"consumed"`
	// Absent when no rank was read, rather than null. A rank in an audit
	// record implies a rank that affected the payout.
	EarnerRank *string `json:"earner_rank,omitempty"`
}

// WalkDTO is one traversal and the decisions along it. Matches the Rust Walk.
//
// StreamID, Rank and StoppedAt are omitted when absent, matching the Rust
// side's skip_serializing_if. That is the opposite rule to
// CommissionEarningDTO.Walk, which is present as null: there, null is the
// recorded fact that no walk was captured.
type WalkDTO struct {
	Index     uint32        `json:"index"`
	SourceID  string        `json:"source_id"`
	Kind      string        `json:"kind"`
	StreamID  *uint32       `json:"stream_id,omitempty"`
	Rank      *string       `json:"rank,omitempty"`
	Steps     []WalkStepDTO `json:"steps"`
	Stop      string        `json:"stop"`
	StoppedAt *string       `json:"stopped_at,omitempty"`
}

// PlanIdentityDTO names the plan the engine actually had when it calculated.
// Matches the Rust PlanIdentity.
type PlanIdentityDTO struct {
	Name    string `json:"name"`
	Version uint32 `json:"version"`
	// "sha256:" plus 64 lowercase hex characters, the same format
	// PlanHash produces and the commission_runs CHECK enforces.
	Hash string `json:"hash"`
}

// CommissionCalculationResultDTO is the shared commission result. Matches the
// Rust CommissionCalculationResult.
type CommissionCalculationResultDTO struct {
	Earnings []CommissionEarningDTO `json:"earnings"`
	Walks    []WalkDTO              `json:"walks"`
	Plan     PlanIdentityDTO        `json:"plan"`
}

// CommissionEarningDTO is the wire format for a single commission earning.
// Matches the Rust CommissionEarning struct.
type CommissionEarningDTO struct {
	EarnerID string `json:"earner_id"`
	SourceID string `json:"source_id"`
	// uint8, not int, to mirror the Rust u8. See TestWireTypesNarrowMirrors.
	Level uint8 `json:"level"`
	// Null means no rate was applied, and it is not the same as a zero rate.
	// The pointer keeps the two apart.
	// No omitempty, for the same reason given on Walk below.
	Rate         *dec.Amount `json:"rate"`
	CVAmount     dec.Amount  `json:"cv_amount"`
	DollarAmount dec.Amount  `json:"dollar_amount"`
	// Index of the walk that produced this earning, and null when none was
	// recorded. No omitempty: stairstep Walk 2 earnings are null, and dropping
	// the key would make that indistinguishable from a missing field.
	Walk *uint32 `json:"walk"`
}

// CalculateGenerationRequest is the input for generation commission calculation.
type CalculateGenerationRequest struct {
	Snapshots map[string]DistributorSnapshotDTO `json:"snapshots"`
	Volume    []VolumeSourceDTO                 `json:"volume"`
}

// CalculateMatrixRequest is the input for matrix commission calculation.
type CalculateMatrixRequest struct {
	Snapshots map[string]DistributorSnapshotDTO `json:"snapshots"`
	Volume    []VolumeSourceDTO                 `json:"volume"`
}

// CalculateStairstepRequest is the input for stairstep commission calculation.
type CalculateStairstepRequest struct {
	Snapshots map[string]DistributorSnapshotDTO `json:"snapshots"`
	Volume    []VolumeSourceDTO                 `json:"volume"`
}

// CalculateBinaryPairingRequest is the input for binary pairing commission calculation.
type CalculateBinaryPairingRequest struct {
	Snapshots    map[string]DistributorSnapshotDTO `json:"snapshots"`
	Volume       []VolumeSourceDTO                 `json:"volume"`
	CarryForward map[string]LegVolumesDTO          `json:"carry_forward,omitempty"`
	Ownership    map[string]string                 `json:"ownership,omitempty"`
}

// LegVolumesDTO is the wire format for binary carry-forward leg volumes.
// Matches the Rust LegVolumes struct.
type LegVolumesDTO struct {
	Left  dec.Amount `json:"left"`
	Right dec.Amount `json:"right"`
}

// BinaryCommissionEarningDTO is the wire format for a single binary pairing
// or cycle-step earning. Matches the Rust BinaryCommissionEarning struct.
type BinaryCommissionEarningDTO struct {
	EarnerID      string     `json:"earner_id"`
	PositionID    string     `json:"position_id"`
	LeftVolume    dec.Amount `json:"left_volume"`
	RightVolume   dec.Amount `json:"right_volume"`
	MatchedVolume dec.Amount `json:"matched_volume"`
	// Ratio echoes the balance ratio the engine reports: 1 for weaker-leg, the
	// leg min/max ratio for volume-ratio mode, and 0 for cycle-step mode. It is
	// reported, not used to compute DollarAmount.
	Ratio dec.Amount `json:"ratio"`
	// Percent echoes the configured pairing commission rate as a fraction in [0, 1] (0.10 = 10%).
	// Cycle-step mode has no per-earning rate and reports 0.
	Percent      dec.Amount `json:"percent"`
	DollarAmount dec.Amount `json:"dollar_amount"`
	Capped       bool       `json:"capped"`
}

// BinaryCalculationResultDTO is the wire format for binary pairing calculation results.
// Matches the Rust BinaryCalculationResponse struct.
type BinaryCalculationResultDTO struct {
	Earnings     []BinaryCommissionEarningDTO `json:"earnings"`
	CarryForward map[string]LegVolumesDTO     `json:"carry_forward"`
}

// PruningMode names how a removal treats the removed node's downline.
type PruningMode string

const (
	PruningAttach          PruningMode = "attach"
	PruningPromoteEarliest PruningMode = "promote_earliest"
	PruningHoldingTank     PruningMode = "holding_tank"
)

// Responsored is one recruit a removal moved, and who it moved them to.
type Responsored struct {
	UserID       string `json:"user_id"`
	NewSponsorID string `json:"new_sponsor_id"`
}

// --- Board plan wire types ---

// CycledMemberOutcome is what happened to the member a board cycle moved out of the top position.
type CycledMemberOutcome string

const (
	CycledMemberReentered CycledMemberOutcome = "reentered"
	CycledMemberWaiting   CycledMemberOutcome = "waiting"
	CycledMemberFinished  CycledMemberOutcome = "finished"
)

// UnmarshalJSON refuses any value other than the declared outcomes.
func (o *CycledMemberOutcome) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("cycle outcome: %w", err)
	}
	switch v := CycledMemberOutcome(s); v {
	case CycledMemberReentered, CycledMemberWaiting, CycledMemberFinished:
		*o = v
		return nil
	}
	return fmt.Errorf("cycle outcome is %s; expected reentered, waiting or finished", b)
}

// EligibilityRule names one commission eligibility rule a member failed.
type EligibilityRule string

const (
	EligibilityMinPersonalVolume    EligibilityRule = "min_personal_volume"
	EligibilityRequireOrderInPeriod EligibilityRule = "require_order_in_period"
	EligibilityEligibleStatuses     EligibilityRule = "eligible_statuses"
)

// known reports whether r is one of the declared rules.
func (r EligibilityRule) known() bool {
	switch r {
	case EligibilityMinPersonalVolume, EligibilityRequireOrderInPeriod, EligibilityEligibleStatuses:
		return true
	}
	return false
}

// UnmarshalJSON refuses any value other than the declared rules.
func (r *EligibilityRule) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("eligibility rule: %w", err)
	}
	if v := EligibilityRule(s); v.known() {
		*r = v
		return nil
	}
	return fmt.Errorf("eligibility rule is %s; expected min_personal_volume, require_order_in_period or eligible_statuses", b)
}

// CycleEventDTO is the wire format for a board cycle event.
// Matches the Rust CycleEvent struct.
type CycleEventDTO struct {
	BoardID             string              `json:"board_id"`
	CycledMember        string              `json:"cycled_member"`
	NewBoards           []string            `json:"new_boards"`
	ReEntryBoard        *string             `json:"re_entry_board"`
	CycledMemberOutcome CycledMemberOutcome `json:"cycled_member_outcome"`
}

// BoardCycleEarningDTO is the wire format for a single board cycle earning.
// Matches the Rust BoardCycleEarning struct.
type BoardCycleEarningDTO struct {
	EarnerID     string     `json:"earner_id"`
	BoardID      string     `json:"board_id"`
	DollarAmount dec.Amount `json:"dollar_amount"`
	CycleNumber  uint32     `json:"cycle_number"`
	Capped       bool       `json:"capped"`
	// FailedEligibilityRules lists the rules the earner failed, in rule order.
	// Empty means eligible (MLM-1271).
	FailedEligibilityRules []EligibilityRule `json:"failed_eligibility_rules"`
}

// UnmarshalJSON reads an earning, and refuses one with no failed_eligibility_rules list.
func (e *BoardCycleEarningDTO) UnmarshalJSON(data []byte) error {
	type plain BoardCycleEarningDTO
	var sent struct {
		plain
		FailedEligibilityRules *[]EligibilityRule `json:"failed_eligibility_rules"`
	}
	if err := json.Unmarshal(data, &sent); err != nil {
		return err
	}
	if sent.FailedEligibilityRules == nil {
		return errors.New("board cycle earning has no failed_eligibility_rules")
	}
	*e = BoardCycleEarningDTO(sent.plain)
	e.FailedEligibilityRules = *sent.FailedEligibilityRules
	return nil
}

// BoardCommissionResultDTO is the wire format for board commission calculation results.
// Matches the Rust BoardCommissionResult struct.
type BoardCommissionResultDTO struct {
	Earnings           []BoardCycleEarningDTO `json:"earnings"`
	UpdatedCycleCounts map[string]uint32      `json:"updated_cycle_counts"`
}

// SavedBoardCycle is one cycle a board plan saved, and the structure that made it.
type SavedBoardCycle struct {
	StructureID uuid.UUID `json:"structure_id"`
	CycleEventDTO
}

// CalculateBoardCommissionsRequest is the input for board cycle commission calculation.
// LoadPlan must run first.
type CalculateBoardCommissionsRequest struct {
	CycleEvents []SavedBoardCycle `json:"cycle_events"`
	// omitempty because a first period legitimately has no prior counts, and the
	// Rust side pairs serde default with null_as_empty here, so absent and null
	// both mean "no counts". The engine has read null fine since HEU-603 — this
	// tag is about keeping the wire tidy, not about avoiding a rejection.
	// Mirrors CarryForward above.
	PeriodCycleCounts map[string]uint32 `json:"period_cycle_counts,omitempty"`
	// Distributors holds each member's facts for the run's own period, keyed
	// by user ID. Send an entry for every cycled member. It has no omitempty,
	// so a nil map is sent as null (MLM-1271).
	Distributors map[string]DistributorPrimitivesDTO `json:"distributors"`
}

// --- Streamline wire types ---

// StreamlineMemberInfoDTO contains a member's positions across streams.
type StreamlineMemberInfoDTO struct {
	Streams []StreamPositionDTO `json:"streams"`
}

// StreamPositionDTO is a member's position in a single stream.
type StreamPositionDTO struct {
	StreamID uint32 `json:"stream_id"`
	Position int    `json:"position"`
	Frozen   bool   `json:"frozen"`
}

// StreamSummaryDTO summarizes a single stream.
type StreamSummaryDTO struct {
	ID          uint32 `json:"id"`
	OwnerID     string `json:"owner_id"`
	MemberCount int    `json:"member_count"`
	Frozen      bool   `json:"frozen"`
	CreatedAt   int64  `json:"created_at"`
}

// CalculateStreamlineRequest is the input for streamline commission calculation.
type CalculateStreamlineRequest struct {
	Snapshots map[string]DistributorSnapshotDTO `json:"snapshots"`
	Volume    []VolumeSourceDTO                 `json:"volume"`
}

// SnapshotResultDTO is the wire format for a take_snapshot response.
// Contains the snapshot format, the tree type and the serialized engine state.
type SnapshotResultDTO struct {
	Format   int             `json:"format"`
	TreeType string          `json:"tree_type"`
	Data     json.RawMessage `json:"data"`
}

// --- Rank evaluation wire types (HEU-443) ---

// EvaluateRanksRequest is the input for the evaluate_ranks op.
// Mirrors the Rust EvaluationInputs struct.
type EvaluateRanksRequest struct {
	Distributors  map[string]DistributorPrimitivesDTO `json:"distributors"`
	VolumeSources []VolumeSourceDTO                   `json:"volume_sources"`
	// HistoryWindow lists the prior period labels in order (e.g. ["2026-05", "2026-04"]).
	// Omitted when empty (omitempty) so callers without history data stay backward-compatible.
	HistoryWindow []string `json:"history_window,omitempty"`
	// History maps distributor UUID strings to per-period rank ordinals.
	// A nil *uint16 value marshals to JSON null, representing "Unranked".
	History map[string]map[string]*uint16 `json:"history,omitempty"`
}

// DistributorPrimitivesDTO is the per-distributor input for rank evaluation.
// Mirrors the Rust DistributorPrimitives struct.
type DistributorPrimitivesDTO struct {
	PersonalVolume   dec.Amount `json:"personal_volume"`
	RetailVolume     dec.Amount `json:"retail_volume"`
	Status           string     `json:"status"`
	HasOrderInPeriod bool       `json:"has_order_in_period"`
	ActiveProducts   []string   `json:"active_products"`
}

// EvaluatedRankDTO is one distributor's evaluated rank.
// Mirrors the Rust EvaluatedRank enum (kind-tagged).
//
// When Kind == "qualified", Rank and Ordinal are populated.
// When Kind == "unranked", Rank and Ordinal are zero values.
type EvaluatedRankDTO struct {
	Kind string `json:"kind"`
	Rank string `json:"rank,omitempty"`
	// Ordinal is uint16 with omitempty. This DTO is receive-only on the Go side
	// today; if a future caller marshals a Qualified rank with Ordinal == 0,
	// the resulting JSON will omit the ordinal field and the Rust deserializer
	// will reject the variant (Qualified requires both rank and ordinal).
	// If marshaling becomes load-bearing, change Ordinal to *uint16 so the
	// presence/absence is explicit rather than collapsed by zero value.
	Ordinal uint16 `json:"ordinal,omitempty"`
}

// EvaluationResultDTO is the full per-distributor rank map for a period.
// Mirrors the Rust EvaluationResult struct.
type EvaluationResultDTO struct {
	Ranks map[string]EvaluatedRankDTO `json:"ranks"`
}
