//! Commission calculation.

pub mod binary;
pub mod board_plan;
pub(crate) mod finalize;
pub mod generation;
pub mod matrix;
pub mod stairstep;
pub mod streamline;
pub mod types;
pub mod unilevel;
pub(crate) mod walk;
pub(crate) mod walk_collector;
pub(crate) mod walk_order;

#[cfg(test)]
pub(crate) mod test_helpers;

pub use binary::calculate_binary_pairing;
pub use board_plan::calculate_board_commissions;
pub use generation::calculate_generation;
pub use matrix::calculate_matrix;
pub use stairstep::calculate_stairstep;
pub use streamline::calculate_streamline;
pub use types::{
    BinaryCalculationResult, BinaryCommissionEarning, BinaryLeg, CalculationError,
    CommissionCalculationResult, CommissionEarning, DistributorSnapshot, LegVolumes, PlanIdentity,
    StepOutcome, VolumeSource, Walk, WalkKind, WalkStep, WalkStop,
};
pub use unilevel::calculate_unilevel;

use serde::{Deserialize, Serialize};

use crate::config::eligibility::CommissionEligibility;
use crate::decimal::AuthoredDec;
use crate::rank::DistributorPrimitives;
use types::DistributorSnapshot as Snapshot;

/// One of the plan's commission eligibility rules.
///
/// The variants are in rule order.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum EligibilityRule {
    /// Personal volume must reach `min_personal_volume`.
    MinPersonalVolume,
    /// The member must have an order in the period, when the plan requires one.
    RequireOrderInPeriod,
    /// The member's status must be in `eligible_statuses`, when the list is not empty.
    EligibleStatuses,
}

impl EligibilityRule {
    /// Every rule, in rule order.
    pub const ALL: [EligibilityRule; 3] = [
        EligibilityRule::MinPersonalVolume,
        EligibilityRule::RequireOrderInPeriod,
        EligibilityRule::EligibleStatuses,
    ];
}

/// The facts about one member that the eligibility rules read.
pub(crate) struct EligibilityFacts<'a> {
    pub personal_volume: AuthoredDec,
    pub has_order_in_period: bool,
    pub status: &'a str,
}

impl<'a> From<&'a Snapshot> for EligibilityFacts<'a> {
    fn from(snapshot: &'a Snapshot) -> Self {
        EligibilityFacts {
            personal_volume: snapshot.personal_volume,
            has_order_in_period: snapshot.has_order_in_period,
            status: &snapshot.status,
        }
    }
}

impl<'a> From<&'a DistributorPrimitives> for EligibilityFacts<'a> {
    fn from(member: &'a DistributorPrimitives) -> Self {
        EligibilityFacts {
            personal_volume: member.personal_volume,
            has_order_in_period: member.has_order_in_period,
            status: &member.status,
        }
    }
}

/// Whether `facts` pass one rule of the plan's eligibility config.
pub(crate) fn rule_holds(
    rule: EligibilityRule,
    facts: &EligibilityFacts<'_>,
    eligibility: &CommissionEligibility,
) -> bool {
    match rule {
        EligibilityRule::MinPersonalVolume => facts.personal_volume >= eligibility.minimum_pv,
        EligibilityRule::RequireOrderInPeriod => {
            !eligibility.require_order_in_period || facts.has_order_in_period
        }
        EligibilityRule::EligibleStatuses => {
            eligibility.eligible_statuses.is_empty()
                || eligibility
                    .eligible_statuses
                    .iter()
                    .any(|s| s == facts.status)
        }
    }
}

/// Check if a distributor meets basic commission eligibility.
///
/// Checks the rules in rule order and stops at the first that fails. It
/// allocates nothing.
pub(crate) fn is_eligible(snapshot: &Snapshot, eligibility: &CommissionEligibility) -> bool {
    let facts = EligibilityFacts::from(snapshot);
    EligibilityRule::ALL
        .iter()
        .all(|rule| rule_holds(*rule, &facts, eligibility))
}

/// The rules `facts` fail, in rule order. Empty means eligible.
pub(crate) fn failed_eligibility_rules(
    facts: &EligibilityFacts<'_>,
    eligibility: &CommissionEligibility,
) -> Vec<EligibilityRule> {
    EligibilityRule::ALL
        .into_iter()
        .filter(|rule| !rule_holds(*rule, facts, eligibility))
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::d;

    /// All three rules switched on.
    fn eligibility() -> CommissionEligibility {
        CommissionEligibility {
            minimum_pv: d!(100),
            require_order_in_period: true,
            eligible_statuses: vec!["active".to_string()],
            active_leg_tiers: vec![],
        }
    }

    fn facts(
        personal_volume: AuthoredDec,
        has_order_in_period: bool,
        status: &str,
    ) -> EligibilityFacts<'_> {
        EligibilityFacts {
            personal_volume,
            has_order_in_period,
            status,
        }
    }

    #[test]
    fn min_personal_volume_holds_at_the_minimum_and_fails_below_it() {
        let rule = EligibilityRule::MinPersonalVolume;
        assert!(rule_holds(
            rule,
            &facts(d!(100.00), true, "active"),
            &eligibility()
        ));
        assert!(!rule_holds(
            rule,
            &facts(d!(99.99), true, "active"),
            &eligibility()
        ));
    }

    #[test]
    fn require_order_in_period_fails_only_when_the_plan_requires_an_order() {
        let rule = EligibilityRule::RequireOrderInPeriod;
        assert!(!rule_holds(
            rule,
            &facts(d!(100), false, "active"),
            &eligibility()
        ));
        assert!(rule_holds(
            rule,
            &facts(d!(100), true, "active"),
            &eligibility()
        ));
        let optional = CommissionEligibility {
            require_order_in_period: false,
            ..eligibility()
        };
        assert!(rule_holds(
            rule,
            &facts(d!(100), false, "active"),
            &optional
        ));
    }

    #[test]
    fn eligible_statuses_fails_a_status_outside_a_non_empty_list() {
        let rule = EligibilityRule::EligibleStatuses;
        assert!(!rule_holds(
            rule,
            &facts(d!(100), true, "suspended"),
            &eligibility()
        ));
        assert!(rule_holds(
            rule,
            &facts(d!(100), true, "active"),
            &eligibility()
        ));
        let any = CommissionEligibility {
            eligible_statuses: vec![],
            ..eligibility()
        };
        assert!(rule_holds(rule, &facts(d!(100), true, "suspended"), &any));
    }

    #[test]
    fn eligibility_rules_serialize_as_their_plan_keys() {
        assert_eq!(
            serde_json::to_string(&EligibilityRule::ALL).unwrap(),
            r#"["min_personal_volume","require_order_in_period","eligible_statuses"]"#
        );
    }

    /// The variant names the derived `Deserialize` hands to `deserialize_enum`.
    fn every_rule_name() -> &'static [&'static str] {
        struct Names(Option<&'static [&'static str]>);
        impl<'de> serde::Deserializer<'de> for &mut Names {
            type Error = serde::de::value::Error;
            fn deserialize_any<V: serde::de::Visitor<'de>>(
                self,
                _: V,
            ) -> Result<V::Value, Self::Error> {
                Err(serde::de::Error::custom("only enums"))
            }
            fn deserialize_enum<V: serde::de::Visitor<'de>>(
                self,
                _: &'static str,
                variants: &'static [&'static str],
                _: V,
            ) -> Result<V::Value, Self::Error> {
                self.0 = Some(variants);
                Err(serde::de::Error::custom("names read"))
            }
            serde::forward_to_deserialize_any! {
                bool i8 i16 i32 i64 i128 u8 u16 u32 u64 u128 f32 f64 char str string
                bytes byte_buf option unit unit_struct newtype_struct seq tuple
                tuple_struct map struct identifier ignored_any
            }
        }
        let mut names = Names(None);
        let _ = <EligibilityRule as serde::Deserialize>::deserialize(&mut names);
        names.0.expect("the derived Deserialize names its variants")
    }

    #[test]
    fn all_lists_every_rule_once() {
        let names = every_rule_name();
        assert_eq!(
            EligibilityRule::ALL.len(),
            names.len(),
            "ALL must list every rule: {names:?}"
        );
        for name in names {
            let rule: EligibilityRule = serde_json::from_value(serde_json::json!(name)).unwrap();
            let listed = EligibilityRule::ALL.iter().filter(|r| **r == rule).count();
            assert_eq!(listed, 1, "{name} is listed {listed} times in ALL");
        }
    }

    #[test]
    fn is_eligible_reads_a_snapshot_through_the_shared_rules() {
        let snapshot = DistributorSnapshot {
            rank: "member".to_string(),
            personal_volume: d!(100),
            status: "active".to_string(),
            has_order_in_period: false,
        };
        assert!(!is_eligible(&snapshot, &eligibility()));
        let ordered = DistributorSnapshot {
            has_order_in_period: true,
            ..snapshot
        };
        assert!(is_eligible(&ordered, &eligibility()));
    }

    fn primitives(
        personal_volume: AuthoredDec,
        has_order_in_period: bool,
        status: &str,
    ) -> DistributorPrimitives {
        DistributorPrimitives {
            personal_volume,
            retail_volume: d!(0),
            status: status.to_string(),
            has_order_in_period,
            active_products: vec![],
        }
    }

    #[test]
    fn failed_eligibility_rules_is_empty_for_an_eligible_member() {
        let member = primitives(d!(100), true, "active");
        assert!(
            failed_eligibility_rules(&EligibilityFacts::from(&member), &eligibility()).is_empty()
        );
    }

    #[test]
    fn failed_eligibility_rules_names_each_rule_alone() {
        for (member, rule) in [
            (
                primitives(d!(99), true, "active"),
                EligibilityRule::MinPersonalVolume,
            ),
            (
                primitives(d!(100), false, "active"),
                EligibilityRule::RequireOrderInPeriod,
            ),
            (
                primitives(d!(100), true, "suspended"),
                EligibilityRule::EligibleStatuses,
            ),
        ] {
            assert_eq!(
                failed_eligibility_rules(&EligibilityFacts::from(&member), &eligibility()),
                vec![rule]
            );
        }
    }

    #[test]
    fn failed_eligibility_rules_lists_all_three_in_rule_order() {
        let member = primitives(d!(0), false, "suspended");
        assert_eq!(
            failed_eligibility_rules(&EligibilityFacts::from(&member), &eligibility()),
            EligibilityRule::ALL.to_vec()
        );
    }
}
