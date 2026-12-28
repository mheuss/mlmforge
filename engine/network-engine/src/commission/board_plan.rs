//! Board plan cycle commission calculator.
//!
//! Computes fixed-amount payouts for cycle events. Each time a member
//! cycles out of a board, they earn `cycle_commission` from the plan
//! config. A per-period cap (`max_cycles_per_period`) limits how many
//! paid cycles a member can accumulate. Cycles beyond the cap are
//! recorded with `capped=true` and `dollar_amount=0`. A cycle whose member
//! fails a commission eligibility rule also pays 0, and its earning lists
//! the failed rules.

use std::collections::{BTreeMap, HashMap};

use uuid::Uuid;

use crate::board_plan::types::{BoardCommissionResult, BoardCycleEarning, CycleEvent};
use crate::commission::types::CalculationError;
use crate::commission::walk::{lowest_missing, lowest_negative_volume};
use crate::commission::{EligibilityFacts, failed_eligibility_rules};
use crate::config::board_plan::BoardPlanConfig;
use crate::config::eligibility::CommissionEligibility;
use crate::decimal::Dec;
use crate::rank::DistributorPrimitives;

/// Calculate board cycle commissions for a set of cycle events.
///
/// Refuses a negative `personal_volume` in any `distributors` entry, then a
/// cycled member with no entry. Each refusal names the lowest user ID.
///
/// Increments each member's cycle count for the period, eligible or not. A
/// cycle pays `cycle_commission` when its count is within
/// `max_cycles_per_period` and its member passes every eligibility rule.
/// Otherwise it pays zero. Prior cycle counts from earlier in the period are
/// passed via `period_cycle_counts`.
pub fn calculate_board_commissions(
    cycle_events: &[CycleEvent],
    period_cycle_counts: &HashMap<Uuid, u32>,
    distributors: &HashMap<Uuid, DistributorPrimitives>,
    config: &BoardPlanConfig,
    eligibility: &CommissionEligibility,
    minor_units: u32,
) -> Result<BoardCommissionResult, CalculationError> {
    let volumes = distributors.iter().map(|(id, d)| (*id, d.personal_volume));
    if let Some((user, volume)) = lowest_negative_volume(volumes) {
        return Err(CalculationError::NegativeDistributorVolume(user, volume));
    }
    let cycled = cycle_events.iter().map(|e| e.cycled_member);
    if let Some(user) = lowest_missing(cycled, distributors) {
        return Err(CalculationError::CycledMemberNotInDistributors(user));
    }

    let mut counts: BTreeMap<Uuid, u32> = period_cycle_counts
        .iter()
        .map(|(member, count)| (*member, *count))
        .collect();
    let mut earnings = Vec::with_capacity(cycle_events.len());

    for event in cycle_events {
        let member = event.cycled_member;
        let facts = distributors
            .get(&member)
            .map(EligibilityFacts::from)
            .ok_or(CalculationError::CycledMemberNotInDistributors(member))?;
        let failed = failed_eligibility_rules(&facts, eligibility);

        let count = counts.entry(member).or_insert(0);
        *count += 1;

        let capped = *count > config.max_cycles_per_period;
        let dollar_amount = if capped || !failed.is_empty() {
            Dec::ZERO
        } else {
            config.cycle_commission.dec().round_minor(minor_units)
        };

        earnings.push(BoardCycleEarning {
            earner_id: member,
            board_id: event.board_id,
            dollar_amount,
            cycle_number: *count,
            capped,
            failed_eligibility_rules: failed,
        });
    }

    Ok(BoardCommissionResult {
        earnings,
        updated_cycle_counts: counts,
    })
}

#[cfg(test)]
mod tests {
    use crate::{assert_d, d};
    use std::num::NonZeroU32;

    use super::*;
    use crate::board_plan::types::CycledMemberOutcome;
    use crate::commission::EligibilityRule;

    fn test_uuid(n: u8) -> Uuid {
        Uuid::from_bytes([n, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0])
    }

    fn test_config() -> BoardPlanConfig {
        BoardPlanConfig {
            cycle_commission: d!(500.0),
            re_entry_enabled: true,
            re_entry_position: crate::config::board_plan::ReEntryPosition::Bottom,
            max_cycles_per_period: 3,
            max_cascade_depth: NonZeroU32::new(10).unwrap(),
            stall_threshold_periods: 3,
            inactive_compression: false,
        }
    }

    fn make_cycle_event(member: Uuid) -> CycleEvent {
        CycleEvent {
            board_id: Uuid::from_u128(1),
            cycled_member: member,
            new_boards: vec![],
            re_entry_board: None,
            cycled_member_outcome: CycledMemberOutcome::Finished,
        }
    }

    fn one_cycle() -> CycleEvent {
        CycleEvent {
            board_id: test_uuid(9),
            cycled_member: test_uuid(1),
            new_boards: vec![],
            re_entry_board: None,
            cycled_member_outcome: CycledMemberOutcome::Finished,
        }
    }

    /// Eligibility with no rule switched on.
    fn open_eligibility() -> CommissionEligibility {
        CommissionEligibility {
            minimum_pv: d!(0),
            require_order_in_period: false,
            eligible_statuses: vec![],
            active_leg_tiers: vec![],
        }
    }

    /// Eligibility with all three rules switched on.
    fn strict_eligibility() -> CommissionEligibility {
        CommissionEligibility {
            minimum_pv: d!(100),
            require_order_in_period: true,
            eligible_statuses: vec!["active".to_string()],
            active_leg_tiers: vec![],
        }
    }

    /// An active member with 100 personal volume and an order in the period.
    fn eligible() -> DistributorPrimitives {
        DistributorPrimitives {
            personal_volume: d!(100),
            retail_volume: d!(0),
            status: "active".to_string(),
            has_order_in_period: true,
            active_products: vec![],
        }
    }

    /// Pays `events` with an eligible entry for each cycled member and `open_eligibility`.
    fn pay(
        events: &[CycleEvent],
        counts: &HashMap<Uuid, u32>,
        config: &BoardPlanConfig,
        minor_units: u32,
    ) -> BoardCommissionResult {
        let distributors: HashMap<Uuid, DistributorPrimitives> = events
            .iter()
            .map(|e| (e.cycled_member, eligible()))
            .collect();
        calculate_board_commissions(
            events,
            counts,
            &distributors,
            config,
            &open_eligibility(),
            minor_units,
        )
        .unwrap()
    }

    #[test]
    fn a_half_cent_cycle_commission_rounds_up() {
        let config = BoardPlanConfig {
            cycle_commission: d!(500.005),
            ..test_config()
        };
        let result = pay(&[one_cycle()], &HashMap::new(), &config, 2);
        assert_d!(result.earnings[0].dollar_amount, 500.01);
    }

    #[test]
    fn a_half_yen_cycle_commission_rounds_up() {
        let config = BoardPlanConfig {
            cycle_commission: d!(1500.5),
            ..test_config()
        };
        let result = pay(&[one_cycle()], &HashMap::new(), &config, 0);
        assert_d!(result.earnings[0].dollar_amount, 1501);
    }

    #[test]
    fn basic_cycle_earning() {
        let config = test_config();
        let member = test_uuid(1);
        let events = vec![make_cycle_event(member)];
        let counts = HashMap::new();

        let result = pay(&events, &counts, &config, 2);

        assert_eq!(result.earnings.len(), 1);
        assert_eq!(result.earnings[0].earner_id, member);
        assert_d!(result.earnings[0].dollar_amount, 500.0);
        assert_eq!(result.earnings[0].cycle_number, 1);
        assert!(!result.earnings[0].capped);
        assert_eq!(*result.updated_cycle_counts.get(&member).unwrap(), 1);
    }

    #[test]
    fn per_period_cap_zeroes_earnings() {
        let config = test_config(); // max_cycles_per_period = 3
        let member = test_uuid(1);
        let events: Vec<CycleEvent> = (0..5).map(|_| make_cycle_event(member)).collect();
        let counts = HashMap::new();

        let result = pay(&events, &counts, &config, 2);

        assert_eq!(result.earnings.len(), 5);

        // First 3 are paid.
        for (i, earning) in result.earnings.iter().enumerate().take(3) {
            assert_d!(earning.dollar_amount, 500.0);
            assert!(!earning.capped);
            assert_eq!(earning.cycle_number, (i + 1) as u32);
        }

        // Last 2 are capped.
        for (i, earning) in result.earnings.iter().enumerate().skip(3) {
            assert_d!(earning.dollar_amount, 0.0);
            assert!(earning.capped);
            assert_eq!(earning.cycle_number, (i + 1) as u32);
        }

        assert_eq!(*result.updated_cycle_counts.get(&member).unwrap(), 5);
    }

    #[test]
    fn existing_cycle_counts_carried_forward() {
        let config = test_config(); // max_cycles_per_period = 3
        let member = test_uuid(1);
        let events = vec![make_cycle_event(member)];

        // Member already has 2 cycles from earlier in the period.
        let mut counts = HashMap::new();
        counts.insert(member, 2);

        let result = pay(&events, &counts, &config, 2);

        assert_eq!(result.earnings.len(), 1);
        // This is cycle #3 (2 prior + 1 new), still within cap.
        assert_eq!(result.earnings[0].cycle_number, 3);
        assert_d!(result.earnings[0].dollar_amount, 500.0);
        assert!(!result.earnings[0].capped);
        assert_eq!(*result.updated_cycle_counts.get(&member).unwrap(), 3);
    }

    #[test]
    fn multiple_members_independent_counts() {
        let config = test_config();
        let alice = test_uuid(1);
        let bob = test_uuid(2);
        let events = vec![make_cycle_event(alice), make_cycle_event(bob)];
        let counts = HashMap::new();

        let result = pay(&events, &counts, &config, 2);

        assert_eq!(result.earnings.len(), 2);

        assert_eq!(result.earnings[0].earner_id, alice);
        assert_d!(result.earnings[0].dollar_amount, 500.0);
        assert_eq!(result.earnings[0].cycle_number, 1);

        assert_eq!(result.earnings[1].earner_id, bob);
        assert_d!(result.earnings[1].dollar_amount, 500.0);
        assert_eq!(result.earnings[1].cycle_number, 1);

        assert_eq!(*result.updated_cycle_counts.get(&alice).unwrap(), 1);
        assert_eq!(*result.updated_cycle_counts.get(&bob).unwrap(), 1);
    }

    #[test]
    fn empty_events_returns_empty() {
        let config = test_config();
        let events: Vec<CycleEvent> = vec![];
        let counts = HashMap::new();

        let result = pay(&events, &counts, &config, 2);

        assert!(result.earnings.is_empty());
        assert!(result.updated_cycle_counts.is_empty());
    }

    #[test]
    fn an_ineligible_cycle_pays_nothing() {
        // One member per case, each failing exactly one rule, so a bug that
        // zeroes pay for only one rule fails the other two cases.
        let cases = [
            (
                DistributorPrimitives {
                    personal_volume: d!(99.99),
                    ..eligible()
                },
                EligibilityRule::MinPersonalVolume,
            ),
            (
                DistributorPrimitives {
                    has_order_in_period: false,
                    ..eligible()
                },
                EligibilityRule::RequireOrderInPeriod,
            ),
            (
                DistributorPrimitives {
                    status: "suspended".to_string(),
                    ..eligible()
                },
                EligibilityRule::EligibleStatuses,
            ),
        ];
        for (facts, rule) in cases {
            let member = test_uuid(1);
            let distributors = HashMap::from([(member, facts)]);
            let result = calculate_board_commissions(
                &[make_cycle_event(member)],
                &HashMap::new(),
                &distributors,
                &test_config(),
                &strict_eligibility(),
                2,
            )
            .unwrap();
            assert_d!(result.earnings[0].dollar_amount, 0, "{rule:?}");
            assert!(!result.earnings[0].capped, "{rule:?}");
            assert_eq!(result.earnings[0].failed_eligibility_rules, vec![rule]);
            assert_eq!(result.updated_cycle_counts[&member], 1, "{rule:?}");
        }
    }

    #[test]
    fn the_failed_rules_are_listed_in_rule_order() {
        let (failing, passing) = (test_uuid(1), test_uuid(2));
        let distributors = HashMap::from([
            (
                failing,
                DistributorPrimitives {
                    personal_volume: d!(50),
                    status: "suspended".to_string(),
                    has_order_in_period: false,
                    ..eligible()
                },
            ),
            (passing, eligible()),
        ]);
        let events = [make_cycle_event(failing), make_cycle_event(passing)];
        let result = calculate_board_commissions(
            &events,
            &HashMap::new(),
            &distributors,
            &test_config(),
            &strict_eligibility(),
            2,
        )
        .unwrap();
        assert_eq!(
            result.earnings[0].failed_eligibility_rules,
            EligibilityRule::ALL.to_vec()
        );
        assert!(result.earnings[1].failed_eligibility_rules.is_empty());
        assert_d!(result.earnings[1].dollar_amount, 500);
    }

    #[test]
    fn capped_and_failed_rules_are_set_independently() {
        let config = BoardPlanConfig {
            max_cycles_per_period: 1,
            ..test_config()
        };
        let (paid, unpaid) = (test_uuid(1), test_uuid(2));
        let distributors = HashMap::from([
            (paid, eligible()),
            (
                unpaid,
                DistributorPrimitives {
                    has_order_in_period: false,
                    ..eligible()
                },
            ),
        ]);
        let events = [
            make_cycle_event(paid),
            make_cycle_event(paid),
            make_cycle_event(unpaid),
            make_cycle_event(unpaid),
        ];
        let result = calculate_board_commissions(
            &events,
            &HashMap::new(),
            &distributors,
            &config,
            &strict_eligibility(),
            2,
        )
        .unwrap();
        let flags: Vec<(bool, bool)> = result
            .earnings
            .iter()
            .map(|e| (e.capped, e.failed_eligibility_rules.is_empty()))
            .collect();
        assert_eq!(
            flags,
            vec![(false, true), (true, true), (false, false), (true, false)]
        );
        assert_d!(result.earnings[0].dollar_amount, 500);
        for earning in &result.earnings[1..] {
            assert_d!(earning.dollar_amount, 0);
        }
        assert_eq!(result.updated_cycle_counts[&unpaid], 2);
    }

    #[test]
    fn a_volume_exactly_at_the_minimum_is_paid_whatever_its_scale() {
        let member = test_uuid(1);
        let distributors = HashMap::from([(
            member,
            DistributorPrimitives {
                personal_volume: d!(100.000),
                ..eligible()
            },
        )]);
        let result = calculate_board_commissions(
            &[make_cycle_event(member)],
            &HashMap::new(),
            &distributors,
            &test_config(),
            &strict_eligibility(),
            2,
        )
        .unwrap();
        assert!(result.earnings[0].failed_eligibility_rules.is_empty());
        assert_d!(result.earnings[0].dollar_amount, 500);
    }

    #[test]
    fn a_negative_volume_is_refused_naming_the_lowest_entry() {
        let distributors = HashMap::from([
            (
                test_uuid(3),
                DistributorPrimitives {
                    personal_volume: d!(-2),
                    ..eligible()
                },
            ),
            (
                test_uuid(2),
                DistributorPrimitives {
                    personal_volume: d!(-1),
                    ..eligible()
                },
            ),
        ]);
        let err = calculate_board_commissions(
            &[],
            &HashMap::new(),
            &distributors,
            &test_config(),
            &open_eligibility(),
            2,
        )
        .unwrap_err();
        assert_eq!(
            err,
            CalculationError::NegativeDistributorVolume(test_uuid(2), d!(-1))
        );
        assert_eq!(
            err.to_string(),
            format!(
                "distributors entry for {} has personal_volume -1; it must not be negative",
                test_uuid(2)
            )
        );
    }

    #[test]
    fn a_cycled_member_with_no_entry_is_refused_naming_the_lowest() {
        let events = [
            make_cycle_event(test_uuid(3)),
            make_cycle_event(test_uuid(2)),
        ];
        let err = calculate_board_commissions(
            &events,
            &HashMap::new(),
            &HashMap::new(),
            &test_config(),
            &open_eligibility(),
            2,
        )
        .unwrap_err();
        assert_eq!(
            err,
            CalculationError::CycledMemberNotInDistributors(test_uuid(2))
        );
        assert_eq!(
            err.to_string(),
            format!(
                "cycled member {} has no entry in distributors",
                test_uuid(2)
            )
        );
    }

    #[test]
    fn a_negative_volume_is_refused_before_a_missing_member() {
        let distributors = HashMap::from([(
            test_uuid(5),
            DistributorPrimitives {
                personal_volume: d!(-1),
                ..eligible()
            },
        )]);
        let err = calculate_board_commissions(
            &[make_cycle_event(test_uuid(1))],
            &HashMap::new(),
            &distributors,
            &test_config(),
            &open_eligibility(),
            2,
        )
        .unwrap_err();
        assert_eq!(
            err,
            CalculationError::NegativeDistributorVolume(test_uuid(5), d!(-1))
        );
    }
}
