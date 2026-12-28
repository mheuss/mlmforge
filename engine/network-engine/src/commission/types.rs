//! Types for commission calculation.

use crate::decimal::{AuthoredDec, Dec};
use serde::{Deserialize, Serialize};
use std::collections::HashMap;
use thiserror::Error;
use uuid::Uuid;

/// Point-in-time facts about a distributor for a commission period.
///
/// Contains only observable data. The calculator derives all eligibility
/// and depth decisions from the compensation plan config.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct DistributorSnapshot {
    /// Current rank name. Always a rank the loaded plan defines.
    ///
    /// "Exists, but unranked" therefore cannot be said. Expressing it needs
    /// a new representation and a protocol bump.
    pub rank: String,

    /// Personal volume generated this period.
    pub personal_volume: AuthoredDec,

    /// Distributor's current status (e.g., "active", "grace", "suspended").
    pub status: String,

    /// Whether the distributor placed at least one order this period.
    pub has_order_in_period: bool,
}

/// A volume event that triggers commission calculation.
///
/// Each volume source produces one upline walk. The walk pays
/// commissions to eligible ancestors based on the rate table.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct VolumeSource {
    /// The distributor who generated this volume.
    pub source_id: Uuid,

    /// Commission volume points generated.
    pub cv_amount: AuthoredDec,
}

/// A single commission earning. One entry per earner per volume source.
///
/// `dollar_amount` is authoritative. It is not always derivable from the other
/// fields, because the factors differ by producing walk, so do not back-compute
/// it or reverse it into a rate.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct CommissionEarning {
    /// The distributor who earned this commission.
    pub earner_id: Uuid,

    /// The distributor whose volume triggered the earning.
    pub source_id: Uuid,

    /// Level in the (possibly compressed) upline walk. 1-indexed.
    pub level: u8,

    /// Rate applied at this level for this rank.
    ///
    /// Null means no rate was applied. It does not mean the rate was zero, and
    /// a reader that collapses the two gets a wrong answer for any payout a
    /// rate did not produce.
    ///
    /// Serialized even when null. Omitting the key would make an unrecorded
    /// rate indistinguishable from a missing field.
    pub rate: Option<Dec>,

    /// Input commission volume from the source.
    pub cv_amount: Dec,

    /// Final payout amount in the plan's base currency.
    pub dollar_amount: Dec,

    /// Index of the walk that produced this earning.
    ///
    /// Null means no walk was recorded, never that no traversal happened.
    /// Stairstep Walk 2 earnings carry null because that traversal is not
    /// instrumented, which design 029 records as a deliberate gap rather
    /// than an oversight.
    ///
    /// Serialized even when null. Omitting the key would make an unrecorded
    /// walk indistinguishable from a missing field, which is the opposite of
    /// the rule the `Walk` optionals follow: there, absent means the fact was
    /// never established; here, null means the fact is that nothing was
    /// recorded.
    pub walk: Option<u32>,
}

/// Errors that halt the entire commission calculation.
#[derive(Debug, PartialEq, Error)]
pub enum CalculationError {
    /// A carried binary leg volume is negative.
    #[error(
        "carried {leg} leg volume for position {position} is {volume}; it must not be negative"
    )]
    NegativeCarriedLegVolume {
        position: Uuid,
        leg: BinaryLeg,
        volume: Dec,
    },

    /// A volume source references a distributor not in the tree.
    #[error("volume source {0} not found in tree")]
    SourceNotInTree(Uuid),

    /// A volume source references a distributor with no snapshot data.
    #[error("volume source {0} not found in snapshot data")]
    SourceNotInSnapshot(Uuid),

    /// A node on a walked upline path has no snapshot.
    #[error("upline node {0} has no snapshot")]
    UplineNotInSnapshot(Uuid),

    /// A distributor the calculation requires has no snapshot.
    #[error("distributor {0} has no snapshot")]
    DistributorNotInSnapshot(Uuid),

    /// A snapshot names a rank the loaded plan does not define.
    #[error("snapshot for {0} names rank {1:?}; the loaded plan's rank ladder does not contain it")]
    UnknownSnapshotRank(Uuid, String),

    /// A volume source has a negative cv_amount.
    #[error("volume source {0} has invalid cv_amount: {1}")]
    InvalidCvAmount(Uuid, AuthoredDec),

    /// A snapshot has a negative personal_volume.
    #[error("snapshot for {0} has personal_volume {1}; it must not be negative")]
    InvalidPersonalVolume(Uuid, AuthoredDec),

    /// A board pay `distributors` entry has a negative personal_volume.
    #[error("distributors entry for {0} has personal_volume {1}; it must not be negative")]
    NegativeDistributorVolume(Uuid, AuthoredDec),

    /// A cycled board member has no `distributors` entry.
    #[error("cycled member {0} has no entry in distributors")]
    CycledMemberNotInDistributors(Uuid),

    /// Commission config failed validation.
    #[error("config error: {0}")]
    ConfigError(String),

    /// A binary pairing percent lies outside [0, 1].
    #[error("pairing percent {0} is outside [0, 1]")]
    PairingPercentOutOfRange(AuthoredDec),

    /// A binary cap is negative.
    #[error("cap_per_period {0} is negative")]
    NegativeCap(AuthoredDec),

    /// A binary cap is not a whole number of the plan currency's minor units.
    #[error("cap_per_period {cap} is not a whole number of {currency} minor units")]
    CapNotWholeMinorUnits { cap: AuthoredDec, currency: String },

    /// The plan's base currency is not in the minor-unit table.
    #[error("plan base_currency {0:?} is not in the minor-unit table")]
    UnknownCurrency(String),

    /// An arithmetic step has no exact result the engine can hold.
    #[error(transparent)]
    Numeric(#[from] crate::decimal::NumericError),

    /// The walks hold more steps than one result carries.
    #[error("walk steps reached {reached}; the limit is {limit}")]
    TooManyWalkSteps { reached: usize, limit: usize },

    /// There are more walks than one result carries.
    #[error("walk records reached {reached}; the limit is {limit}")]
    TooManyWalkRecords { reached: usize, limit: usize },

    /// The tree's topology does not match the structure config it pays against.
    /// Paying against a mismatched tree computes commissions on the wrong shape.
    #[error(
        "matrix tree for structure '{structure}' does not match config: \
         width {actual_width} vs expected {expected_width}"
    )]
    TreeConfigMismatch {
        structure: String,
        expected_width: u8,
        actual_width: u8,
    },
}

/// One of a binary position's two legs.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum BinaryLeg {
    Left,
    Right,
}

impl std::fmt::Display for BinaryLeg {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(match self {
            BinaryLeg::Left => "left",
            BinaryLeg::Right => "right",
        })
    }
}

/// Per-distributor leg volumes carried from the previous period.
///
/// Used as both input (carry-forward from prior period) and output
/// (post-payout state for the next period) of binary commission
/// calculation.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct LegVolumes {
    pub left: Dec,
    pub right: Dec,
}

/// A single binary pairing commission earning.
///
/// One entry per distributor who earned a pairing bonus. No entry for
/// zero matched volume or ineligible distributors.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct BinaryCommissionEarning {
    /// The distributor who owns this position and receives the payout.
    /// In single-position mode, same as position_id.
    pub earner_id: Uuid,

    /// The tree position (income center) that generated this earning.
    /// In single-position mode, same as earner_id.
    pub position_id: Uuid,

    /// Total volume in the left leg (current period + carry-forward).
    pub left_volume: Dec,

    /// Total volume in the right leg (current period + carry-forward).
    pub right_volume: Dec,

    /// Volume matched between legs: min(left, right).
    pub matched_volume: Dec,

    /// The balance ratio reported with this earning: 1 for WeakerLeg, min/max
    /// for VolumeRatio, 0 for cycle-step. It is reported, not used to compute
    /// `dollar_amount`.
    pub ratio: Dec,

    /// The pairing percent from config.
    pub percent: Dec,

    /// Final payout amount after multiplier and cap.
    pub dollar_amount: Dec,

    /// True if a per-period cap set this earning's amount.
    pub capped: bool,
}

/// Result of a binary pairing commission calculation.
///
/// Contains earnings for distributors who earned pairing bonuses
/// and updated carry-forward state for every distributor in the tree.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct BinaryCalculationResult {
    /// Earnings for distributors who earned a pairing bonus.
    pub earnings: Vec<BinaryCommissionEarning>,

    /// Post-payout leg volumes for every distributor in the tree.
    /// Keyed by user_id. Includes non-earners (they accumulate volume).
    pub carry_forward: HashMap<Uuid, LegVolumes>,
}

/// Which traversal mechanic produced a walk.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum WalkKind {
    Level,
    Generation,
}

/// What happened to a node the walk visited.
///
/// Both variants are consumed. Non-consuming skips are not recorded at all, so
/// a walk's `steps` is the consumed subset of the path, not the full ordered
/// node list.
///
/// `Forfeited` deliberately does not say why the level was forfeited. One
/// of its branches is a per-distributor depth cap, which design 029
/// names `depth_cap` and forbids shipping as an outcome until HEU-556
/// settles whether it is independently verifiable. Naming that branch
/// correctly would break 029; naming it anything else would assert a
/// reason the code does not support.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum StepOutcome {
    /// The node earned.
    Paid,
    /// The node consumed a level without earning.
    Forfeited,
}

/// How a walk ended.
///
/// One variant per real exit. A traversal that cannot make one of these
/// claims emits no walk at all.
///
/// **Precedence, when more than one would fire at the same node:**
/// `MaxDepthReached`, then `BoundaryReached`, then `MaxGenerationsReached`.
///
/// Only the first pair is an observation about existing code:
/// `walk_level_commissions` checks the `max_depth` break before it calls
/// the caller's `should_stop` predicate. Named by condition rather than by
/// line, because those line numbers have rotted twice. Stating the order
/// makes reordering those two a contract change rather than a silent shift
/// in what the response says.
///
/// The third position is a **forward requirement on the generation
/// emitter**, not a description. `MaxGenerationsReached` comes from
/// `count_generations_upward`, a different traversal, and generation plans
/// pass `|_| false` as their predicate, so `BoundaryReached` cannot fire on
/// a generation walk today. The ordering is fixed now so the two emitters
/// cannot disagree later.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum WalkStop {
    /// The upline ran out. No node caused this, so `stopped_at` is absent.
    RootReached,
    /// The configured depth limit.
    MaxDepthReached,
    /// The caller's stop predicate.
    ///
    /// Named for the boundary rather than for stairstep's breakaway,
    /// because the predicate is caller-supplied and stairstep is only its
    /// current user. If a calculator ever passes a predicate that is not a
    /// boundary in any meaningful sense, this name stops being honest and
    /// must change before that caller ships.
    BoundaryReached,
    /// The configured generation limit.
    MaxGenerationsReached,
}

/// One visited node and what the walk decided about it.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct WalkStep {
    pub node_id: Uuid,

    pub outcome: StepOutcome,

    /// Whether this step advanced the walk's level counter.
    ///
    /// **Always `true` today.** Both `StepOutcome` variants consume, and
    /// non-consuming skips (compression, pass-up, a dynamic threshold) are not
    /// recorded at all, so no emitted step carries `false`. While that holds,
    /// `steps.len()` reconstructs the counter. Once the taxonomy phase starts
    /// recording non-consuming steps it becomes a count of consumed steps
    /// instead.
    ///
    /// The field is here rather than deferred because the taxonomy phase
    /// starts recording non-consuming steps, and HEU-46 persists this
    /// column. Adding it later would mean a schema change and a backfill
    /// where every existing row means `true`.
    ///
    /// Do not emit `false` before that phase lands. A `false` here would break
    /// `steps.len()` for every reader written against the current behavior.
    pub consumed: bool,

    /// The rank the calculator read for this node.
    ///
    /// Named `earner_rank` rather than `rank` because stairstep Walk 2's
    /// differential resolves its rate from both the ancestor's rank and the
    /// breakaway's. The narrow name stops the field being widened by
    /// assumption when those earnings arrive.
    ///
    /// Absent where no rank was read, never null-and-present. A rank in an
    /// audit record implies a rank that affected the payout, so emitting one
    /// the calculation never used is misleading.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub earner_rank: Option<String>,
}

/// One traversal, and the decisions along it.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Walk {
    /// Position in the response's total order. Earnings reference this.
    ///
    /// **Not knowable at construction.** Design 029 requires indexes to come
    /// from a defined total order applied across the whole response, never
    /// from the order walks happened to be emitted in.
    ///
    /// The emitters set this to a collector id, unique within one
    /// calculator's collector. `walk_order::assign_indexes` then sorts the
    /// response's walks into the total order and replaces every collector id
    /// with the real index, returning the map callers use to translate their
    /// earnings' references.
    ///
    /// So a `Walk` seen between emission and assignment holds emission order,
    /// not a position. Only the assembled result's indexes are positions.
    pub index: u32,

    /// The distributor whose volume triggered the traversal.
    pub source_id: Uuid,

    pub kind: WalkKind,

    /// Streamline context. Absent for every other calculator.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub stream_id: Option<u32>,

    /// Generation SameRank context. Absent otherwise.
    ///
    /// When present, always a rank the plan defines.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub rank: Option<String>,

    /// Visited nodes in order, consumed steps only.
    pub steps: Vec<WalkStep>,

    /// How the traversal ended.
    pub stop: WalkStop,

    /// The node the walk stopped at, meaning the one it did **not** visit.
    ///
    /// Present for every stop except `RootReached`, where the upline ran out
    /// and naming a node would be false. Absent means no node caused the
    /// stop, never that the node is unknown.
    ///
    /// **It is never in `steps`.** All three node-caused breaks fire at the
    /// top of the loop, before the node is decided about, so this names the
    /// next ancestor the walk would have considered. "Considered" rather
    /// than "visited" because the generation loop's next statement can skip
    /// a non-breakaway node outright. Joining `stopped_at`
    /// against the step list finds nothing, and that is correct. Naming the
    /// last visited node instead would repeat the final entry of `steps`,
    /// and a field that duplicates another field is worse than absent in an
    /// audit record.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub stopped_at: Option<Uuid>,
}

/// The plan the engine actually had when it calculated.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PlanIdentity {
    /// The plan's display name, as `CompensationPlan.name`.
    pub name: String,

    /// The plan's schema version, as `CompensationPlan.version`. Not the
    /// NDJSON protocol version, which moves independently.
    pub version: u32,
    /// `sha256:<64 lowercase hex>`, over the raw `load_plan` bytes.
    pub hash: String,
}

/// What a commission calculator returns.
///
/// Supersedes design 017's bare `Vec<CommissionEarning>` return contract.
/// The earnings list inside keeps 017's shape exactly.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct CommissionCalculationResult {
    pub earnings: Vec<CommissionEarning>,
    pub walks: Vec<Walk>,
    pub plan: PlanIdentity,
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::commission::test_helpers::uuid_from_index;
    use crate::d;

    #[test]
    fn walk_serializes_with_absent_optional_context() {
        let walk = Walk {
            index: 7,
            source_id: uuid_from_index(1),
            kind: WalkKind::Level,
            stream_id: None,
            rank: None,
            steps: vec![WalkStep {
                node_id: uuid_from_index(2),
                outcome: StepOutcome::Paid,
                consumed: true,
                earner_rank: Some("member".to_string()),
            }],
            stop: WalkStop::RootReached,
            stopped_at: None,
        };
        let json = serde_json::to_value(&walk).expect("serialize walk");
        // Wire strings belong to every_wire_string_is_pinned. This test owns
        // the omission rule and field identity.
        assert!(
            json.get("stream_id").is_none(),
            "absent context must not serialize: {json}"
        );
        assert!(
            json.get("stopped_at").is_none(),
            "absent stopped_at must not serialize: {json}"
        );
        assert!(
            json.get("rank").is_none(),
            "absent rank must be omitted, not null: {json}"
        );
        // Distinct UUIDs above, so a serializer that swapped these two or
        // dropped one would fail here rather than pass on a shared nil.
        assert_eq!(json["index"], 7);
        assert_eq!(json["source_id"], uuid_from_index(1).to_string());
        assert_eq!(json["steps"][0]["node_id"], uuid_from_index(2).to_string());
    }

    #[test]
    fn a_walk_round_trips_through_its_own_serialized_form() {
        // The omitted-optional case is the common one: every level walk omits
        // stream_id and rank, and every root_reached walk omits stopped_at.
        //
        // This round-trips without `#[serde(default)]` because serde treats
        // `Option<T>` specially — an absent field deserializes to `None` on
        // its own. `default` would be required if any of these stopped being
        // an `Option` while keeping `skip_serializing_if`, which is the
        // change this test exists to catch.
        let walk = Walk {
            index: 3,
            source_id: Uuid::nil(),
            kind: WalkKind::Level,
            stream_id: None,
            rank: None,
            steps: vec![WalkStep {
                node_id: Uuid::nil(),
                outcome: StepOutcome::Forfeited,
                consumed: true,
                earner_rank: None,
            }],
            stop: WalkStop::RootReached,
            stopped_at: None,
        };
        let json = serde_json::to_string(&walk).expect("serialize walk");
        let back: Walk = serde_json::from_str(&json).expect("deserialize walk");
        assert_eq!(back, walk);
    }

    // The three functions below go through an exhaustive `match` rather than
    // a literal list, so adding a variant fails to compile until someone
    // writes its wire string.
    //
    // That forces a name to be DECLARED, not VERIFIED. The loops below still
    // iterate bare arrays, so a new variant can get a match arm and never be
    // compared against serde's output. Closing that needs a compile-time
    // variant count, which is unstable. Add new variants to both places.
    fn stop_wire_name(stop: WalkStop) -> &'static str {
        match stop {
            WalkStop::RootReached => "root_reached",
            WalkStop::MaxDepthReached => "max_depth_reached",
            WalkStop::BoundaryReached => "boundary_reached",
            WalkStop::MaxGenerationsReached => "max_generations_reached",
        }
    }

    fn outcome_wire_name(outcome: StepOutcome) -> &'static str {
        match outcome {
            StepOutcome::Paid => "paid",
            StepOutcome::Forfeited => "forfeited",
        }
    }

    fn kind_wire_name(kind: WalkKind) -> &'static str {
        match kind {
            WalkKind::Level => "level",
            WalkKind::Generation => "generation",
        }
    }

    #[test]
    fn earning_walk_serializes_as_null_when_absent_and_a_number_when_set() {
        // The opposite rule to the Walk optionals, deliberately. There, an
        // absent key means the fact was never established. Here, null means
        // the fact IS that no walk was recorded, which stairstep Walk 2
        // relies on. Omitting the key would collapse the two.
        let earning = CommissionEarning {
            earner_id: uuid_from_index(1),
            source_id: uuid_from_index(2),
            level: 1,
            rate: Some(d!(0.05)),
            cv_amount: d!(100.0),
            dollar_amount: d!(5.0),
            walk: None,
        };
        let json = serde_json::to_value(&earning).expect("serialize earning");
        assert!(
            json.get("walk").is_some(),
            "walk must be present even when null: {json}"
        );
        assert!(
            json["walk"].is_null(),
            "walk must be null, not omitted: {json}"
        );

        let recorded = CommissionEarning {
            walk: Some(4),
            ..earning
        };
        let json = serde_json::to_value(&recorded).expect("serialize earning");
        assert_eq!(json["walk"], 4);
    }

    #[test]
    fn earning_rate_serializes_as_null_when_absent_and_a_number_when_set() {
        // Same rule as walk above. A currency floor applies no rate, so null
        // is the fact rather than a missing field.
        let earning = CommissionEarning {
            earner_id: uuid_from_index(1),
            source_id: uuid_from_index(2),
            level: 1,
            rate: None,
            cv_amount: d!(100.0),
            dollar_amount: d!(5.0),
            walk: None,
        };
        let json = serde_json::to_value(&earning).expect("serialize earning");
        assert!(
            json.get("rate").is_some(),
            "rate must be present even when null: {json}"
        );
        assert!(
            json["rate"].is_null(),
            "rate must be null, not omitted: {json}"
        );

        let rated = CommissionEarning {
            rate: Some(d!(0.05)),
            ..earning
        };
        let json = serde_json::to_value(&rated).expect("serialize earning");
        assert_eq!(json["rate"], 0.05);
    }

    #[test]
    fn every_wire_string_is_pinned() {
        // These strings are persisted by HEU-46. Changing one orphans every
        // row carrying the old value, so pin them rather than trusting the
        // rename_all attribute.
        for stop in [
            WalkStop::RootReached,
            WalkStop::MaxDepthReached,
            WalkStop::BoundaryReached,
            WalkStop::MaxGenerationsReached,
        ] {
            assert_eq!(
                serde_json::to_value(stop).expect("serialize stop"),
                stop_wire_name(stop)
            );
        }

        for outcome in [StepOutcome::Paid, StepOutcome::Forfeited] {
            assert_eq!(
                serde_json::to_value(outcome).expect("serialize outcome"),
                outcome_wire_name(outcome)
            );
        }

        for kind in [WalkKind::Level, WalkKind::Generation] {
            assert_eq!(
                serde_json::to_value(kind).expect("serialize kind"),
                kind_wire_name(kind)
            );
        }
    }

    #[test]
    fn stopped_at_is_omitted_when_none_and_present_when_some() {
        // Scoped to what this file can actually prove. The rule that ties a
        // stop to whether it names a node needs a producer to check against.
        // The real emitters are covered separately, in the walk tests.
        let with_node = Walk {
            index: 0,
            source_id: uuid_from_index(1),
            kind: WalkKind::Level,
            stream_id: None,
            rank: None,
            steps: Vec::new(),
            stop: WalkStop::MaxDepthReached,
            stopped_at: Some(uuid_from_index(9)),
        };
        let json = serde_json::to_value(&with_node).expect("serialize walk");
        assert_eq!(json["stopped_at"], uuid_from_index(9).to_string());

        let without = Walk {
            stop: WalkStop::RootReached,
            stopped_at: None,
            ..with_node
        };
        let json = serde_json::to_value(&without).expect("serialize walk");
        assert!(
            json.get("stopped_at").is_none(),
            "None must be omitted, not null: {json}"
        );
    }

    #[test]
    fn a_populated_walk_round_trips_through_its_own_serialized_form() {
        // The all-None case is covered above. This is the one with more to go
        // wrong: every optional present, a non-Level kind, a non-root stop.
        let walk = Walk {
            index: 4,
            source_id: uuid_from_index(1),
            kind: WalkKind::Generation,
            stream_id: Some(2),
            rank: Some("silver".to_string()),
            steps: vec![WalkStep {
                node_id: uuid_from_index(3),
                outcome: StepOutcome::Paid,
                consumed: true,
                earner_rank: Some("gold".to_string()),
            }],
            stop: WalkStop::MaxGenerationsReached,
            stopped_at: Some(uuid_from_index(4)),
        };
        let json = serde_json::to_string(&walk).expect("serialize walk");
        let back: Walk = serde_json::from_str(&json).expect("deserialize walk");
        assert_eq!(back, walk);
    }

    #[test]
    fn plan_identity_serializes_its_three_keys() {
        // Serialization only. This does NOT verify the cross-language hash
        // format: no Rust code produces or validates a plan hash yet, so the
        // assertions below check a literal this test wrote. The real contract
        // lives in `internal/networkengine/plan_hash.go` and the
        // `commission_runs` CHECK, and HEU-641 Task 17 tests it end to end.
        let identity = PlanIdentity {
            name: "Integration Test Plan".to_string(),
            version: 2,
            hash: format!("sha256:{}", "a1b2c3d4".repeat(8)),
        };
        let json = serde_json::to_value(&identity).expect("serialize identity");
        assert_eq!(json["name"], "Integration Test Plan");
        assert_eq!(json["version"], 2);

        let hash = json["hash"].as_str().expect("hash is a string");
        let hex = hash
            .strip_prefix("sha256:")
            .expect("hash must carry the sha256: prefix");
        assert_eq!(
            hex.len(),
            64,
            "expected 64 hex characters, got {}",
            hex.len()
        );
        assert!(
            hex.chars()
                .all(|c| c.is_ascii_digit() || c.is_ascii_lowercase()),
            "hash must be lowercase hex: {hash}"
        );
    }

    #[test]
    fn calculation_result_serializes_its_three_keys() {
        let result = CommissionCalculationResult {
            earnings: Vec::new(),
            walks: Vec::new(),
            plan: PlanIdentity {
                name: "Test".to_string(),
                version: 2,
                hash: format!("sha256:{}", "0".repeat(64)),
            },
        };
        let json = serde_json::to_value(&result).expect("serialize result");
        // Empty collections serialize as [], never null. A null here would
        // read to the Go client as "no walks recorded" rather than "none".
        assert_eq!(json["earnings"], serde_json::json!([]));
        assert_eq!(json["walks"], serde_json::json!([]));
        assert!(json["plan"].is_object());
    }

    #[test]
    fn tree_config_mismatch_message_names_structure_and_values() {
        let err = CalculationError::TreeConfigMismatch {
            structure: "Test".to_string(),
            expected_width: 3,
            actual_width: 2,
        };
        let msg = err.to_string();
        assert!(
            msg.contains("Test"),
            "message must name the structure: {msg}"
        );
        assert!(msg.contains("does not match config"), "message: {msg}");
        assert!(msg.contains("width 2 vs expected 3"), "message: {msg}");
    }

    #[test]
    fn upline_not_in_snapshot_message_names_the_node() {
        let id = uuid_from_index(2);
        let err = CalculationError::UplineNotInSnapshot(id);
        assert_eq!(err.to_string(), format!("upline node {id} has no snapshot"));
    }

    #[test]
    fn distributor_not_in_snapshot_message_names_the_distributor() {
        let id = uuid_from_index(4);
        let err = CalculationError::DistributorNotInSnapshot(id);
        assert_eq!(err.to_string(), format!("distributor {id} has no snapshot"));
    }

    #[test]
    fn a_numeric_error_reads_through_a_calculation_error() {
        let one: crate::decimal::Dec = "1".parse().unwrap();
        let err = one.floor_div(crate::decimal::Dec::ZERO).unwrap_err();
        assert_eq!(
            CalculationError::from(err).to_string(),
            "cannot floor-divide 1 by 0: the divisor is zero"
        );
    }

    #[test]
    fn every_output_type_writes_normalized_numbers() {
        let two: Dec = d!(2.000000);
        let half: Dec = d!(0.5);
        let zero = half.try_sub(half).unwrap();
        assert_eq!(format!("{zero:?}"), "Dec(0.0)");
        let texts = [
            serde_json::to_string(&CommissionEarning {
                earner_id: uuid_from_index(1),
                source_id: uuid_from_index(2),
                level: 1,
                rate: Some(two),
                cv_amount: zero,
                dollar_amount: two,
                walk: None,
            })
            .unwrap(),
            serde_json::to_string(&BinaryCommissionEarning {
                earner_id: uuid_from_index(1),
                position_id: uuid_from_index(1),
                left_volume: two,
                right_volume: zero,
                matched_volume: two,
                ratio: zero,
                percent: two,
                dollar_amount: zero,
                capped: false,
            })
            .unwrap(),
            serde_json::to_string(&LegVolumes {
                left: two,
                right: zero,
            })
            .unwrap(),
            serde_json::to_string(&crate::board_plan::types::BoardCycleEarning {
                earner_id: uuid_from_index(1),
                board_id: uuid_from_index(2),
                dollar_amount: two,
                cycle_number: 1,
                capped: false,
                failed_eligibility_rules: vec![],
            })
            .unwrap(),
            serde_json::to_string(&VolumeSource {
                source_id: uuid_from_index(1),
                cv_amount: d!(2.000000),
            })
            .unwrap(),
        ];
        for text in &texts {
            assert!(!text.contains(":2.0"), "{text}");
            assert!(!text.contains(":0.0"), "{text}");
        }
        assert!(
            texts[0].contains(r#""rate":2,"cv_amount":0,"dollar_amount":2,"#),
            "{}",
            texts[0]
        );
        assert!(
            texts[1].contains(r#""left_volume":2,"right_volume":0,"matched_volume":2,"ratio":0,"percent":2,"dollar_amount":0,"#),
            "{}",
            texts[1]
        );
        assert_eq!(texts[2], r#"{"left":2,"right":0}"#);
        assert!(texts[3].contains(r#""dollar_amount":2,"#), "{}", texts[3]);
        assert!(texts[4].contains(r#""cv_amount":2}"#), "{}", texts[4]);
    }
}
