//! Shared test helpers for unit and integration tests.
//!
//! This module is intentionally public so `tests/` can reuse a single set of
//! constructors. It is not part of the stable runtime API for production
//! callers. Keep it narrow and biased toward obvious defaults.

use rust_decimal_macros::dec;
use uuid::Uuid;

use crate::decimal::{AuthoredDec, Dec};

use crate::commission::DistributorSnapshot;
use crate::config::bonus::BonusConfig;
use crate::config::eligibility::CommissionEligibility;
use crate::config::payout::{CapEnforcement, CapsConfig, PayoutConfig, PayoutMethod};
use crate::config::period::{PeriodConfig, PeriodLength};
use crate::config::placement::PlacementConfig;
use crate::config::rank::{
    DemotionPolicy, RankDefinition, RankFeaturesConfig, RankQualification, RankTrackingConfig,
};
use crate::config::volume::VolumeConfig;
use crate::config::{CompensationPlan, PlanStructureId, StructureConfig};

/// Build a minimal `CompensationPlan` for testing.
///
/// Takes a pre-wrapped `StructureConfig` and eligibility rules. Ranks, bonuses,
/// payout, caps, and placement use sensible test defaults.
pub fn build_test_plan(
    eligibility: CommissionEligibility,
    structure: StructureConfig,
    structure_name: &str,
) -> CompensationPlan {
    CompensationPlan {
        name: "Test Plan".to_string(),
        version: 2,
        structures: vec![structure],
        period: PeriodConfig {
            length: PeriodLength::Month,
            start_date: jiff::civil::date(2026, 3, 1),
            payout_lag_days: 14,
        },
        volume: VolumeConfig {
            inhibit_signup_volume: false,
            base_currency: "USD".to_string(),
            volume_to_dollar_multiplier: AuthoredDec::new(dec!(1.0)),
            deduct_qualifying_volume: false,
        },
        ranks: vec![make_rank("associate", 1, vec![structure_name.to_string()])],
        rank_tracking: RankTrackingConfig {
            track_achieved_rank: false,
        },
        rank_features: RankFeaturesConfig {
            constraints_enabled: false,
            overrides_enabled: false,
        },
        eligibility,
        bonuses: BonusConfig {
            matching: None,
            sponsor: None,
            fast_start: None,
            rank_advancement: None,
            leadership_development: None,
            infinity: None,
            lifestyle: None,
            pool: None,
            matrix_completion: None,
            position: None,
            board_cycling: None,
        },
        payout: PayoutConfig {
            currency: "USD".to_string(),
            minimum_payout: AuthoredDec::new(dec!(50.0)),
            allow_partial_payout: true,
            payment_methods: vec![PayoutMethod {
                method_type: "bank_transfer".to_string(),
                fee: AuthoredDec::new(dec!(2.50)),
            }],
        },
        caps: CapsConfig {
            per_distributor_cap: None,
            company_payout_cap_percent: AuthoredDec::new(dec!(0.42)),
            enforcement: CapEnforcement::ProRata,
            enable_clawback: false,
        },
        placement: PlacementConfig {
            donated_placement: None,
            holding_tank: None,
            binary_placement: None,
        },
    }
}

/// Deterministic UUID from a test index.
///
/// Byte 15 is set to 0xFF to avoid collisions with the arena tombstone
/// sentinel (`Uuid::nil`). The index is encoded as a little-endian u128
/// in the remaining bytes.
pub fn uuid_from_index(i: usize) -> Uuid {
    let mut bytes = (i as u128).to_le_bytes();
    bytes[15] = 0xFF;
    Uuid::from_bytes(bytes)
}

/// Deterministic plan structure ID from a test number.
pub fn plan_structure_id(n: u32) -> PlanStructureId {
    PlanStructureId::parse(&format!("5a000000-0000-4000-8000-{n:012}"))
        .expect("PlanStructureId::parse refused the id built from the test number")
}

/// Default "member" snapshot used by property tests.
pub fn member_snapshot() -> DistributorSnapshot {
    DistributorSnapshot {
        rank: "member".to_string(),
        personal_volume: AuthoredDec::new(dec!(100.0)),
        status: "active".to_string(),
        has_order_in_period: true,
    }
}

/// Snapshot with the standard active/test defaults but a custom rank.
pub fn snapshot_with_rank(rank: &str) -> DistributorSnapshot {
    DistributorSnapshot {
        rank: rank.to_string(),
        ..member_snapshot()
    }
}

/// Rank with empty qualification requirements and promotion-only demotion.
pub fn make_rank(name: &str, ordinal: u16, qualified_structures: Vec<String>) -> RankDefinition {
    RankDefinition {
        name: name.to_string(),
        ordinal,
        qualification: RankQualification {
            structures: vec![],
            required_products: vec![],
            window: None,
            tenure: None,
        },
        qualified_structures,
        demotion_policy: DemotionPolicy::PromotionOnly,
    }
}

/// A plan identity for tests that need to call a commission calculator but
/// are not testing identity itself.
///
/// The hash is a valid shape, `sha256:` plus 64 lowercase hex, so a test that
/// does assert on the format sees something real rather than a placeholder
/// that would pass a weaker check.
pub fn test_plan_identity() -> crate::commission::PlanIdentity {
    crate::commission::PlanIdentity {
        name: "Test Plan".to_string(),
        version: 2,
        hash: format!("sha256:{}", "0".repeat(64)),
    }
}

/// Builds a decimal test value from its literal text.
pub trait FromLiteral {
    fn from_literal(text: &str) -> Self;
}

impl FromLiteral for Dec {
    fn from_literal(text: &str) -> Self {
        text.parse()
            .unwrap_or_else(|e| panic!("test literal {text:?}: {e}"))
    }
}

impl FromLiteral for AuthoredDec {
    fn from_literal(text: &str) -> Self {
        text.parse()
            .unwrap_or_else(|e| panic!("test literal {text:?}: {e}"))
    }
}

/// A decimal test literal whose type comes from context: `d!(10.10)`, `d!(-0.5)`.
#[doc(hidden)]
#[macro_export]
macro_rules! d {
    ($($literal:tt)+) => {
        <_ as $crate::test_support::FromLiteral>::from_literal(
            &::std::stringify!($($literal)+).replace([' ', '_'], ""),
        )
    };
}

/// Builds a test value of the same type as `_like` from its literal text.
pub fn like<T: FromLiteral>(_like: &T, text: &str) -> T {
    T::from_literal(text)
}

/// Asserts that `actual` equals a decimal literal of `actual`'s own type.
#[doc(hidden)]
#[macro_export]
macro_rules! assert_d {
    (@check $actual:expr, $text:expr $(, $($message:tt)+)?) => {
        match &$actual {
            actual => ::core::assert_eq!(
                actual,
                &$crate::test_support::like(actual, &$text.replace('_', ""))
                $(, $($message)+)?
            ),
        }
    };
    ($actual:expr, - $literal:literal $(, $($message:tt)+)?) => {
        $crate::assert_d!(@check $actual, ::std::concat!("-", ::std::stringify!($literal)) $(, $($message)+)?)
    };
    ($actual:expr, $literal:literal $(, $($message:tt)+)?) => {
        $crate::assert_d!(@check $actual, ::std::stringify!($literal) $(, $($message)+)?)
    };
}

/// Builds change sets for tests.
pub mod change_set {
    use uuid::Uuid;

    use crate::tree::change::Step;

    /// A deterministic, non-nil user ID.
    pub fn u(n: u16) -> Uuid {
        super::uuid_from_index(n.into())
    }

    /// Collects steps in call order.
    #[derive(Default)]
    pub struct ChangeSetBuilder {
        steps: Vec<Step>,
    }

    impl ChangeSetBuilder {
        /// Starts an empty change set.
        pub fn new() -> Self {
            Self::default()
        }

        /// Adds a `place_root` step.
        pub fn root(mut self, user_id: Uuid, enrolled_at: i64) -> Self {
            self.steps.push(Step::PlaceRoot {
                user_id,
                enrolled_at,
            });
            self
        }

        /// Adds a `place` step.
        pub fn place(
            mut self,
            user_id: Uuid,
            parent_id: Uuid,
            position: Option<u8>,
            sponsor_id: Uuid,
            enrolled_at: i64,
        ) -> Self {
            self.steps.push(Step::Place {
                user_id,
                parent_id,
                position,
                sponsor_id,
                enrolled_at,
            });
            self
        }

        /// Adds a `move` step.
        pub fn move_to(mut self, user_id: Uuid, parent_id: Uuid, position: Option<u8>) -> Self {
            self.steps.push(Step::Move {
                user_id,
                parent_id,
                position,
            });
            self
        }

        /// Adds a `detach_leaf` step.
        pub fn detach_leaf(mut self, user_id: Uuid) -> Self {
            self.steps.push(Step::DetachLeaf { user_id });
            self
        }

        /// Adds a `detach_node` step.
        pub fn detach_node(mut self, user_id: Uuid) -> Self {
            self.steps.push(Step::DetachNode { user_id });
            self
        }

        /// Adds a `detach_subtree` step.
        pub fn detach_subtree(mut self, user_id: Uuid, to_tank: bool) -> Self {
            self.steps.push(Step::DetachSubtree { user_id, to_tank });
            self
        }

        /// Adds a `set_sponsor` step.
        pub fn set_sponsor(mut self, user_id: Uuid, sponsor_id: Uuid) -> Self {
            self.steps.push(Step::SetSponsor {
                user_id,
                sponsor_id,
            });
            self
        }

        /// The steps, in call order.
        pub fn build(self) -> Vec<Step> {
            self.steps
        }
    }

    #[cfg(test)]
    mod tests {
        use super::*;
        use crate::tree::binary::BinaryTree;
        use crate::tree::change::ChangeSets;
        use crate::tree::matrix::MatrixTree;
        use crate::tree::unilevel::UnilevelTree;

        fn two_nodes(position: Option<u8>) -> Vec<Step> {
            ChangeSetBuilder::new()
                .root(u(1), 1)
                .place(u(2), u(1), position, u(1), 2)
                .build()
        }

        #[test]
        fn builder_builds_a_unilevel_tree() {
            let mut tree = UnilevelTree::new();
            tree.apply_change(&two_nodes(None)).unwrap();
            let entries = tree.get_subtree(u(1)).unwrap();
            assert_eq!(entries.len(), 2);
            assert_eq!(entries[1].parent_id, Some(u(1)));
            assert_eq!(entries[1].sponsor_id, Some(u(1)));
        }

        #[test]
        fn builder_builds_binary_and_matrix_trees() {
            let mut binary = BinaryTree::new();
            binary.apply_change(&two_nodes(Some(0))).unwrap();
            let entries = binary.get_subtree(u(1)).unwrap();
            assert_eq!(entries.len(), 2);
            assert_eq!(entries[1].parent_id, Some(u(1)));
            assert_eq!(entries[1].sponsor_id, Some(u(1)));
            assert_eq!(entries[1].position, Some(0));

            let mut matrix = MatrixTree::new(2).unwrap();
            matrix.apply_change(&two_nodes(Some(1))).unwrap();
            let entries = matrix.get_subtree(u(1)).unwrap();
            assert_eq!(entries.len(), 2);
            assert_eq!(entries[1].position, Some(1));
        }

        #[test]
        fn builder_emits_every_step_kind() {
            let steps = ChangeSetBuilder::new()
                .root(u(1), 9)
                .place(u(2), u(1), Some(3), u(3), 7)
                .move_to(u(2), u(4), Some(5))
                .detach_leaf(u(2))
                .detach_node(u(3))
                .detach_subtree(u(4), true)
                .set_sponsor(u(5), u(1))
                .build();
            assert_eq!(
                steps,
                vec![
                    Step::PlaceRoot {
                        user_id: u(1),
                        enrolled_at: 9
                    },
                    Step::Place {
                        user_id: u(2),
                        parent_id: u(1),
                        position: Some(3),
                        sponsor_id: u(3),
                        enrolled_at: 7
                    },
                    Step::Move {
                        user_id: u(2),
                        parent_id: u(4),
                        position: Some(5)
                    },
                    Step::DetachLeaf { user_id: u(2) },
                    Step::DetachNode { user_id: u(3) },
                    Step::DetachSubtree {
                        user_id: u(4),
                        to_tank: true
                    },
                    Step::SetSponsor {
                        user_id: u(5),
                        sponsor_id: u(1)
                    },
                ]
            );
            assert_eq!(
                ChangeSetBuilder::new().detach_subtree(u(4), false).build(),
                vec![Step::DetachSubtree {
                    user_id: u(4),
                    to_tank: false
                }]
            );
        }

        #[test]
        fn u_is_deterministic_and_never_nil() {
            assert_eq!(u(7), u(7));
            assert_ne!(u(0), Uuid::nil());
            assert_ne!(u(1), u(256));
        }
    }
}

#[cfg(test)]
mod tests {
    use crate::decimal::Dec;

    fn dec(text: &str) -> Dec {
        text.parse().unwrap()
    }

    #[test]
    fn assert_d_accepts_an_equal_value() {
        let rate = dec("0.07");
        crate::assert_d!(rate, 0.07);
    }

    #[test]
    #[should_panic(expected = "assertion `left == right` failed")]
    fn assert_d_panics_on_an_unequal_value() {
        let rate = dec("0.07");
        crate::assert_d!(rate, 0.08);
    }

    #[test]
    fn assert_d_takes_a_negative_literal_and_a_message() {
        let rate = dec("-0.5");
        crate::assert_d!(rate, -0.5, "rate for level {}", 1);
    }

    #[test]
    #[should_panic(expected = "rate for level 1")]
    fn assert_d_reports_its_message_on_a_mismatch() {
        let rate = dec("0.07");
        crate::assert_d!(rate, 0.08, "rate for level {}", 1);
    }

    #[test]
    fn assert_d_keeps_a_temporary_alive_for_the_comparison() {
        crate::assert_d!(*std::cell::RefCell::new(dec("0.07")).borrow(), 0.07);
    }

    #[test]
    fn d_builds_the_value_its_literal_names() {
        let positive: Dec = crate::d!(10.10);
        let negative: Dec = crate::d!(-0.5);
        let exponent: Dec = crate::d!(1e-9);
        let grouped: Dec = crate::d!(10_000.25);
        assert_eq!(
            (positive, negative, exponent, grouped),
            (dec("10.10"), dec("-0.5"), dec("1e-9"), dec("10000.25"))
        );
    }
}
