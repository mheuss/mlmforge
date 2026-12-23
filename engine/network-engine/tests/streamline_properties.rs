mod common;

use common::{cents, uuid_from_index, walk_order_fingerprint};
use network_engine::config::streamline::{FreezeOnDemotion, StreamAssignmentMode};
use network_engine::d;
use network_engine::decimal::Dec;
use network_engine::streamline::engine::{StreamlineConfig, StreamlineEngine};
use proptest::prelude::*;
use std::collections::HashSet;

fn default_config() -> StreamlineConfig {
    StreamlineConfig {
        assignment_mode: StreamAssignmentMode::SponsorStream,
        enrollment_stream_choice: false,
        freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
    }
}

/// Builds an engine with `member_count` members in a single linear chain.
fn build_engine(member_count: usize) -> StreamlineEngine {
    let mut engine = StreamlineEngine::new(default_config(), 1000);
    for i in 1..=member_count {
        let sponsor = if i == 1 {
            uuid_from_index(0)
        } else {
            uuid_from_index(1)
        };
        engine
            .add_member(uuid_from_index(i), sponsor, 1000 + i as i64, None)
            .expect("fixture construction should succeed");
    }
    engine
}

// ---------------------------------------------------------------------------
// Property 1: User-stream consistency
// ---------------------------------------------------------------------------

proptest! {
    #[test]
    fn user_stream_consistency(member_count in 1_usize..20) {
        let engine = build_engine(member_count);

        // Every user in user_streams has a position in that stream's tree.
        for i in 1..=member_count {
            let user = uuid_from_index(i);
            if let Some(stream_ids) = engine.get_member_streams(user) {
                for &sid in stream_ids {
                    let stream = engine.get_stream(sid).expect("stream exists");
                    assert!(stream.tree.contains(user),
                        "user {:?} listed in stream {} but not in tree", user, sid);
                }
            }
        }

        // Every tree member's user_streams entry includes this stream.
        for stream in engine.all_streams() {
            for uid in stream.tree.user_ids() {
                let member_streams = engine.get_member_streams(uid);
                assert!(member_streams.is_some_and(|ids| ids.contains(&stream.id)),
                    "user {:?} in stream {} tree but user_streams doesn't reference that stream",
                    uid, stream.id);
            }
        }
    }
}

// ---------------------------------------------------------------------------
// Property 2: Frozen streams reject their owner's placement
// ---------------------------------------------------------------------------

proptest! {
    #[test]
    fn frozen_streams_reject_their_owners_placement(member_count in 1_usize..10) {
        let choice_config = StreamlineConfig {
            assignment_mode: StreamAssignmentMode::SponsorStream,
            enrollment_stream_choice: true,
            freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
        };
        let mut engine = StreamlineEngine::new(choice_config, 1000);
        for i in 1..=member_count {
            let sponsor = if i == 1 { uuid_from_index(0) } else { uuid_from_index(1) };
            engine
                .add_member(uuid_from_index(i), sponsor, 1000 + i as i64, None)
                .expect("fixture construction should succeed");
        }

        // Expand and freeze.
        engine.expand_streams(uuid_from_index(1), 3, 2000).expect("expansion should succeed");
        engine.update_stream_allowance(uuid_from_index(1), 1, 2000).expect("freeze should succeed");

        // Assert freeze precondition: exactly 2 frozen streams.
        let frozen_count = (2..=3_u32)
            .filter(|&sid| engine.get_stream(sid).is_some_and(|s| s.frozen))
            .count();
        prop_assert_eq!(frozen_count, 2, "expected 2 frozen streams after freeze to 1");

        // The owner's placement in each frozen stream should fail.
        let new_user = uuid_from_index(100);
        for sid in 2..=3_u32 {
            if let Some(stream) = engine.get_stream(sid) {
                if stream.frozen {
                    let result = engine.add_member(
                        new_user, uuid_from_index(1), 3000, Some(sid),
                    );
                    prop_assert!(result.is_err(), "the owner's placement in frozen stream {} should fail", sid);
                }
            }
        }
    }
}

// ---------------------------------------------------------------------------
// Property 3: Stream count matches allowance
// ---------------------------------------------------------------------------

proptest! {
    #[test]
    fn stream_count_matches_allowance(
        initial_expand in 2_u32..6,
        freeze_to in 1_u32..3,
    ) {
        let mut engine = build_engine(1);
        let user = uuid_from_index(1);

        engine.expand_streams(user, initial_expand, 2000).expect("expansion should succeed");
        let unfrozen_before = engine.unfrozen_streams().count() as u32;
        prop_assert_eq!(unfrozen_before, initial_expand);

        let target = freeze_to.min(initial_expand);
        let _ = engine.update_stream_allowance(user, target, 2000).expect("allowance update should succeed");
        let unfrozen_after = engine.unfrozen_streams().count() as u32;
        prop_assert_eq!(unfrozen_after, target);
        prop_assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn a_joiners_seat_count_matches_allowance(
        initial_expand in 2_u32..6,
        freeze_to in 1_u32..6,
        raise_to in 1_u32..6,
        owner_leaves in any::<bool>(),
    ) {
        let mut engine = build_engine(2);
        let joiner = uuid_from_index(2);
        let unfrozen_seats = |engine: &StreamlineEngine| {
            let info = engine.get_member_info(joiner).expect("the joiner holds a seat");
            info.streams.iter().filter(|seat| !seat.frozen).count() as u32
        };

        engine.expand_streams(joiner, initial_expand, 2000).expect("expansion should succeed");
        prop_assert_eq!(unfrozen_seats(&engine), initial_expand);

        if owner_leaves {
            engine.remove_member(uuid_from_index(1), 2001).expect("removal should succeed");
        }
        engine.update_stream_allowance(joiner, freeze_to, 2002).expect("allowance update should succeed");
        prop_assert_eq!(unfrozen_seats(&engine), freeze_to);

        engine.expand_streams(joiner, raise_to, 2003).expect("expansion should succeed");
        prop_assert_eq!(unfrozen_seats(&engine), freeze_to.max(raise_to));
        prop_assert_eq!(engine.validate_restored(), Ok(()));
    }
}

// ---------------------------------------------------------------------------
// Property 4: No orphan streams
// ---------------------------------------------------------------------------

proptest! {
    #[test]
    fn no_orphan_streams(member_count in 1_usize..15) {
        let mut engine = build_engine(member_count);
        engine.expand_streams(uuid_from_index(1), 3, 2000).expect("expansion should succeed");

        let summaries = engine.list_streams();
        let mut all_owner_ids = HashSet::new();
        for s in &summaries {
            all_owner_ids.insert(s.owner_id);
            // Stream must exist.
            assert!(engine.get_stream(s.id).is_some(),
                "stream {} in list_streams but not accessible", s.id);
        }

        // Every owner should be a member or at least the bootstrap user.
        for oid in &all_owner_ids {
            if !oid.is_nil() {
                assert!(engine.contains_member(*oid),
                    "stream owner {:?} is not a member", oid);
            }
        }
    }
}

// ---------------------------------------------------------------------------
// Property 5: Commission walk completeness (monoline)
// ---------------------------------------------------------------------------

proptest! {
    #[test]
    fn commission_walk_completeness(chain_depth in 2_usize..8) {
        use std::collections::HashMap;
        use network_engine::commission::calculate_streamline;
        use network_engine::commission::types::{DistributorSnapshot, VolumeSource};
        use network_engine::config::streamline::{StreamlineCommissionConfig, StreamlineLevel};
        use network_engine::config::StreamlineStructureConfig;

        let engine = build_engine(chain_depth);

        // Monoline: all thresholds are the lowest rank.
        let max_depth = (chain_depth - 1) as u8; // depth from bottom to top
        let levels: Vec<StreamlineLevel> = (1..=max_depth).map(|l| StreamlineLevel {
            level: l,
            min_rank: "member".to_string(),
            percent: d!(0.05),
        }).collect();

        let structure = StreamlineStructureConfig {
            id: network_engine::test_support::plan_structure_id(1),
            name: "Test".to_string(),
            streamline_commission: StreamlineCommissionConfig {
                volume_to_dollar_multiplier: Some(d!(1.0)),
                max_depth,
                levels,
                stream_config: None,
            },
        };

        let plan = common::build_base_plan(
            common::permissive_eligibility(),
            network_engine::config::StructureConfig::Streamline(structure.clone()),
            "Test",
        );

        let mut snapshots = HashMap::new();
        for i in 1..=chain_depth {
            snapshots.insert(uuid_from_index(i), DistributorSnapshot {
                rank: "member".to_string(),
                personal_volume: d!(150.0),
                status: "active".to_string(),
                has_order_in_period: true,
            });
        }

        // Volume at the bottom of the chain.
        let volume = vec![VolumeSource {
            source_id: uuid_from_index(chain_depth),
            cv_amount: d!(100.0),
        }];

        let earnings = calculate_streamline(&engine, &plan, &structure, &snapshots, &volume, &network_engine::test_support::test_plan_identity())
            .expect("calculation should not fail")
            .earnings;

        // In a fully qualified monoline, earnings = min(chain_depth - 1, max_depth).
        let expected = (chain_depth - 1).min(max_depth as usize);
        prop_assert_eq!(earnings.len(), expected,
            "expected {} earnings for chain depth {}, max_depth {}, got {}",
            expected, chain_depth, max_depth, earnings.len());

        // No duplicate earners.
        let earner_ids: HashSet<_> = earnings.iter().map(|e| e.earner_id).collect();
        prop_assert_eq!(earner_ids.len(), earnings.len(), "duplicate earners detected");
    }
}

// ---------------------------------------------------------------------------
// Property 6: Commission dollar-value law (monoline)
// ---------------------------------------------------------------------------

proptest! {
    /// Every streamline earning's dollar amount must equal
    /// `cv_amount * broad_pct * volume_to_dollar_multiplier * level.percent`,
    /// where streamline hardcodes `broad_pct = 1.0` (streamline.rs:137) and the
    /// per-level rate comes from the config-built rate table (walk.rs:519-524).
    ///
    /// Companion to `commission_walk_completeness`: that pins the earner set,
    /// this pins the money. Stays in the clean monoline, fully-qualified
    /// regime (no compression/skip) where the law holds per earner. Uses
    /// distinct per-level percents so a level->rate mapping bug can't hide
    /// behind a uniform rate, and rebuilds `expected` from the same
    /// `structure.streamline_commission.levels` the calculator reads.
    #[test]
    fn commission_dollar_value_law(
        chain_depth in 2_usize..8,
        cv_amount in cents(100, 1_000_000),
        multiplier in cents(10, 500),
    ) {
        use std::collections::HashMap;
        use network_engine::commission::calculate_streamline;
        use network_engine::commission::types::{DistributorSnapshot, VolumeSource};
        use network_engine::config::streamline::{StreamlineCommissionConfig, StreamlineLevel};
        use network_engine::config::StreamlineStructureConfig;

        let engine = build_engine(chain_depth);

        // Monoline: every level qualifies at the lowest rank. Distinct
        // per-level percents (0.01, 0.02, ...) so the level->rate mapping is
        // actually exercised, not masked by a uniform rate.
        let max_depth = (chain_depth - 1) as u8;
        let levels: Vec<StreamlineLevel> = (1..=max_depth).map(|l| StreamlineLevel {
            level: l,
            min_rank: "member".to_string(),
            percent: format!("{l}e-2").parse().unwrap(),
        }).collect();

        let structure = StreamlineStructureConfig {
            id: network_engine::test_support::plan_structure_id(1),
            name: "Test".to_string(),
            streamline_commission: StreamlineCommissionConfig {
                volume_to_dollar_multiplier: Some(multiplier),
                max_depth,
                levels,
                stream_config: None,
            },
        };

        let plan = common::build_base_plan(
            common::permissive_eligibility(),
            network_engine::config::StructureConfig::Streamline(structure.clone()),
            "Test",
        );

        let mut snapshots = HashMap::new();
        for i in 1..=chain_depth {
            snapshots.insert(uuid_from_index(i), DistributorSnapshot {
                rank: "member".to_string(),
                personal_volume: d!(150.0),
                status: "active".to_string(),
                has_order_in_period: true,
            });
        }

        // Volume at the bottom of the chain.
        let volume = vec![VolumeSource {
            source_id: uuid_from_index(chain_depth),
            cv_amount,
        }];

        let earnings = calculate_streamline(&engine, &plan, &structure, &snapshots, &volume, &network_engine::test_support::test_plan_identity())
            .expect("calculation should not fail")
            .earnings;

        // Fully-qualified monoline pays at least one level, so the law is
        // exercised on real earnings and the property keeps its teeth.
        prop_assert!(!earnings.is_empty(), "expected at least one earning");

        // streamline.rs:137 hardcodes broad_pct = 1.0.
        let broad_pct: Dec = d!(1.0);
        let cfg_levels = &structure.streamline_commission.levels;
        for earning in &earnings {
            let percent = cfg_levels
                .iter()
                .find(|l| l.level == earning.level)
                .map(|l| l.percent)
                .expect("earning level should map to a configured streamline level");

            let expected = cv_amount
                .dec()
                .try_mul(broad_pct)
                .unwrap()
                .try_mul(multiplier)
                .unwrap()
                .try_mul(percent)
                .unwrap()
                .round_minor(2);
            prop_assert!(
                earning.dollar_amount == expected,
                "level {}: dollar {} != cv {} * broad {} * mult {} * pct {} = {}",
                earning.level,
                earning.dollar_amount,
                cv_amount,
                broad_pct,
                multiplier,
                percent,
                expected
            );
        }
    }
}

// ---------------------------------------------------------------------------
// Property 7: Declared-level permutation invariance
// ---------------------------------------------------------------------------

proptest! {
    /// `calculate_streamline` must pair each threshold and rate with the level
    /// its entry *declares*, not with the entry's position in the vector. So
    /// permuting a contiguous table cannot change the earnings (HEU-612).
    ///
    /// The unit test `shuffled_table_pairs_threshold_to_declared_level` pins
    /// one hardcoded 3-element permutation. This covers the general case: a
    /// placement bug that only shows at four or more levels, or one that
    /// depends on where the maximum sits in the vector, survives the unit test
    /// and dies here.
    ///
    /// Levels carry distinct percents AND distinct ascending min_ranks, so
    /// both halves of the pairing are load-bearing. Distributors sit at a
    /// middle rank, which means the thresholds actually gate: a misplaced
    /// threshold changes who earns, not just what they are paid. Comparing the
    /// two runs rather than a predicted value is the point — the property is
    /// invariance, and `calculate_streamline` sorts before returning, so the
    /// comparison is order-stable.
    #[test]
    fn permuting_a_contiguous_table_does_not_change_earnings(
        (level_count, keys) in (2_usize..6)
            .prop_flat_map(|n| (Just(n), prop::collection::vec(any::<u64>(), n))),
    ) {
        use std::collections::HashMap;
        use network_engine::commission::calculate_streamline;
        use network_engine::commission::types::{DistributorSnapshot, VolumeSource};
        use network_engine::config::streamline::{StreamlineCommissionConfig, StreamlineLevel};
        use network_engine::config::StreamlineStructureConfig;
        use network_engine::test_support::make_rank;

        let chain_depth = level_count + 1;
        let engine = build_engine(chain_depth);

        // Level i requires rank "r{i}" at ordinal i, and pays 0.01 * i.
        let sorted: Vec<StreamlineLevel> = (1..=level_count)
            .map(|i| StreamlineLevel {
                level: i as u8,
                min_rank: format!("r{i}"),
                percent: format!("{i}e-2").parse().unwrap(),
            })
            .collect();

        // Shuffle by sorting a copy against the generated keys. Deterministic
        // for a given input, and a permutation by construction.
        let mut order: Vec<usize> = (0..sorted.len()).collect();
        order.sort_by_key(|&i| keys[i]);
        let shuffled: Vec<StreamlineLevel> =
            order.iter().map(|&i| sorted[i].clone()).collect();

        let run = |levels: Vec<StreamlineLevel>| {
            let structure = StreamlineStructureConfig {
                id: network_engine::test_support::plan_structure_id(1),
                name: "Test".to_string(),
                streamline_commission: StreamlineCommissionConfig {
                    volume_to_dollar_multiplier: Some(d!(1.0)),
                    max_depth: level_count as u8,
                    levels,
                    stream_config: None,
                },
            };
            let mut plan = common::build_base_plan(
                common::permissive_eligibility(),
                network_engine::config::StructureConfig::Streamline(structure.clone()),
                "Test",
            );
            plan.ranks = (1..=level_count)
                .map(|i| make_rank(&format!("r{i}"), i as u16, vec!["Test".to_string()]))
                .collect();

            // Everyone sits at r2, a middle rank, so levels above it are gated
            // out and levels at or below it pay. A misplaced threshold moves
            // that boundary.
            let mut snapshots = HashMap::new();
            for i in 1..=chain_depth {
                snapshots.insert(uuid_from_index(i), DistributorSnapshot {
                    rank: "r2".to_string(),
                    personal_volume: d!(150.0),
                    status: "active".to_string(),
                    has_order_in_period: true,
                });
            }

            let volume = vec![VolumeSource {
                source_id: uuid_from_index(chain_depth),
                cv_amount: d!(100.0),
            }];

            calculate_streamline(&engine, &plan, &structure, &snapshots, &volume, &network_engine::test_support::test_plan_identity())
                .expect("a contiguous table must calculate")
            .earnings
        };

        let from_sorted = run(sorted);
        let from_shuffled = run(shuffled);
        // Equality is trivially true if both runs return nothing, which is how
        // this property would rot into a vacuous pass. Property 6 guards the
        // same way.
        prop_assert!(!from_sorted.is_empty(), "fixture must produce earnings");
        prop_assert_eq!(from_sorted, from_shuffled);
    }
}

// ---------------------------------------------------------------------------
// Property 8: walk indexes ignore stream map iteration order
// ---------------------------------------------------------------------------

/// The member placed under the owner in the given stream, from stream 2 up.
fn stream_recruit(stream: u32) -> uuid::Uuid {
    uuid_from_index(100 + stream as usize)
}

/// The member placed beneath stream 1's root.
fn stream_one_child() -> uuid::Uuid {
    uuid_from_index(201)
}

/// An engine with `stream_count` streams, each with member 1 at its top and
/// one recruit beneath.
fn build_multi_stream_engine(stream_count: u32) -> StreamlineEngine {
    let config = StreamlineConfig {
        enrollment_stream_choice: true,
        ..default_config()
    };
    let mut engine = StreamlineEngine::new(config, 1000);

    // The first member bootstraps stream 1 and owns every stream expanded into.
    engine
        .add_member(uuid_from_index(1), uuid_from_index(99), 1000, None)
        .expect("bootstrap should succeed");
    engine
        .expand_streams(uuid_from_index(1), stream_count, 1001)
        .expect("expansion should succeed");

    for s in 2..=stream_count {
        engine
            .add_member(
                stream_recruit(s),
                uuid_from_index(1),
                1000 + s as i64,
                Some(s),
            )
            .expect("stream recruit should place");
    }

    engine
        .add_member(stream_one_child(), uuid_from_index(1), 2000, None)
        .expect("stream 1 child should place");

    engine
}

proptest! {
    /// A walk index comes from the response's total order, never from the
    /// order the engine's stream map iterates in.
    ///
    /// Two engines, not one engine twice. A single `HashMap` repeats its own
    /// iteration order, so re-running against one engine is vacuous, which
    /// `commission/streamline.rs` already records at its single-stream test.
    /// Two separately constructed maps get different `RandomState` keys, so
    /// they iterate differently over identical content.
    #[test]
    fn walk_indexes_ignore_stream_map_iteration_order(stream_count in 2_u32..6) {
        use std::collections::HashMap;
        use network_engine::commission::calculate_streamline;
        use network_engine::commission::types::{DistributorSnapshot, VolumeSource};
        use network_engine::config::streamline::{StreamlineCommissionConfig, StreamlineLevel};
        use network_engine::config::StreamlineStructureConfig;

        let levels = vec![StreamlineLevel {
            level: 1,
            min_rank: "member".to_string(),
            percent: d!(0.05),
        }];
        let structure = StreamlineStructureConfig {
            id: network_engine::test_support::plan_structure_id(1),
            name: "Test".to_string(),
            streamline_commission: StreamlineCommissionConfig {
                volume_to_dollar_multiplier: Some(d!(1.0)),
                max_depth: 1,
                levels,
                stream_config: None,
            },
        };
        let plan = common::build_base_plan(
            common::permissive_eligibility(),
            network_engine::config::StructureConfig::Streamline(structure.clone()),
            "Test",
        );

        let snapshot = DistributorSnapshot {
            rank: "member".to_string(),
            personal_volume: d!(150.0),
            status: "active".to_string(),
            has_order_in_period: true,
        };
        let mut snapshots = HashMap::new();
        snapshots.insert(uuid_from_index(1), snapshot.clone());
        snapshots.insert(stream_one_child(), snapshot.clone());
        for s in 2..=stream_count {
            snapshots.insert(stream_recruit(s), snapshot.clone());
        }

        // One source per stream.
        let mut volume = vec![VolumeSource { source_id: stream_one_child(), cv_amount: d!(100.0) }];
        for s in 2..=stream_count {
            volume.push(VolumeSource { source_id: stream_recruit(s), cv_amount: d!(100.0) });
        }

        let identity = network_engine::test_support::test_plan_identity();
        let run = |engine: &StreamlineEngine| {
            calculate_streamline(engine, &plan, &structure, &snapshots, &volume, &identity)
                .expect("calculation should not fail")
        };

        let with_newest_frozen = || {
            let mut engine = build_multi_stream_engine(stream_count);
            let demoted = engine
                .update_stream_allowance(uuid_from_index(1), stream_count - 1, 3000)
                .expect("a demotion by one should succeed");
            assert_eq!(demoted.frozen, vec![stream_count], "the newest stream should freeze");
            engine
        };
        let engine_a = with_newest_frozen();
        let engine_b = with_newest_frozen();

        // Two separately built maps provably get different RandomState keys,
        // because RandomState::new bumps a thread-local counter. Different keys
        // do not guarantee a different order for a table this small, though: at
        // stream_count 2 roughly half of cases would place the two streams the
        // same way round and compare two identical emission orders, proving
        // nothing. Rejecting those makes every counted case one where the
        // orders genuinely disagree, rather than trusting the aggregate.
        let emission_order = |e: &StreamlineEngine| -> Vec<u32> {
            e.all_streams().map(|s| s.id).collect()
        };
        prop_assume!(emission_order(&engine_a) != emission_order(&engine_b));

        let a = run(&engine_a);
        let b = run(&engine_b);

        // Guards against the assertions below passing on two empty lists, and
        // against a fixture that stops spanning more than one stream.
        prop_assert!(a.walks.len() >= 2, "need walks from at least two streams, got {}", a.walks.len());
        let streams_seen: HashSet<_> = a.walks.iter().map(|w| w.stream_id).collect();
        prop_assert!(streams_seen.len() >= 2, "all walks came from one stream, so ordering is untested");
        prop_assert!(
            streams_seen.contains(&Some(stream_count)),
            "the frozen stream {} was not walked", stream_count
        );

        prop_assert_eq!(walk_order_fingerprint(&a.walks), walk_order_fingerprint(&b.walks));
        // The whole result, not just the walks: earnings and plan identity are
        // part of what must not move.
        prop_assert_eq!(a, b);
    }
}

// ---------------------------------------------------------------------------
// Property 9: a purchase pays each upline once, from one stream
// ---------------------------------------------------------------------------

#[test]
fn each_source_pays_each_upline_once_from_one_stream() {
    use common::streamline_ops::{ops, streamline_config, streamline_step};
    use network_engine::commission::calculate_streamline;
    use network_engine::commission::types::{DistributorSnapshot, VolumeSource};
    use network_engine::config::StreamlineStructureConfig;
    use network_engine::config::streamline::{StreamlineCommissionConfig, StreamlineLevel};
    use proptest::strategy::ValueTree;
    use proptest::test_runner::TestRunner;
    use std::collections::HashMap;

    let structure = StreamlineStructureConfig {
        id: network_engine::test_support::plan_structure_id(1),
        name: "Test".to_string(),
        streamline_commission: StreamlineCommissionConfig {
            volume_to_dollar_multiplier: Some(d!(1.0)),
            max_depth: 5,
            levels: (1..=5)
                .map(|level| StreamlineLevel {
                    level,
                    min_rank: "member".to_string(),
                    percent: d!(0.05),
                })
                .collect(),
            stream_config: None,
        },
    };
    let plan = common::build_base_plan(
        common::permissive_eligibility(),
        network_engine::config::StructureConfig::Streamline(structure.clone()),
        "Test",
    );
    let identity = network_engine::test_support::test_plan_identity();
    let snapshot = DistributorSnapshot {
        rank: "member".to_string(),
        personal_volume: d!(150.0),
        status: "active".to_string(),
        has_order_in_period: true,
    };

    let mut runner = TestRunner::deterministic();
    let mut reached = 0usize;
    let mut cases = 0usize;
    for round_robin in [false, true] {
        for choice in [false, true] {
            for freeze in [FreezeOnDemotion::FreezeOwner, FreezeOnDemotion::NoEffect] {
                for run in 0..128 {
                    let case = format!(
                        "round_robin={round_robin} choice={choice} freeze={freeze:?} run={run}"
                    );
                    let sequence = ops()
                        .new_tree(&mut runner)
                        .unwrap_or_else(|e| panic!("{case}: no sequence generated: {e}"))
                        .current();
                    let mut engine =
                        StreamlineEngine::new(streamline_config(round_robin, choice, freeze), 1000);
                    let (mut live, mut next) = (Vec::new(), 0);
                    for op in sequence {
                        streamline_step(&mut engine, &mut live, &mut next, op);
                    }
                    let members: Vec<_> = engine.member_ids().collect();
                    if members.is_empty() {
                        continue;
                    }
                    cases += 1;
                    let snapshots: HashMap<_, _> =
                        members.iter().map(|m| (*m, snapshot.clone())).collect();
                    let volume: Vec<VolumeSource> = members
                        .iter()
                        .map(|m| VolumeSource {
                            source_id: *m,
                            cv_amount: d!(100.0),
                        })
                        .collect();
                    let result = calculate_streamline(
                        &engine, &plan, &structure, &snapshots, &volume, &identity,
                    )
                    .unwrap_or_else(|e| panic!("{case}: calculation failed: {e}"));

                    let owners: HashSet<_> =
                        engine.list_streams().iter().map(|s| s.owner_id).collect();
                    for source in &members {
                        let earnings: Vec<_> = result
                            .earnings
                            .iter()
                            .filter(|e| e.source_id == *source)
                            .collect();
                        let streams: HashSet<_> = earnings
                            .iter()
                            .map(|e| {
                                result
                                    .walks
                                    .iter()
                                    .find(|w| Some(w.index) == e.walk)
                                    .unwrap_or_else(|| {
                                        panic!("{case}: an earning names no walk in the result")
                                    })
                                    .stream_id
                                    .unwrap_or_else(|| panic!("{case}: a walk names no stream"))
                            })
                            .collect();
                        assert!(
                            streams.len() <= 1,
                            "{case}: {source} paid from streams {streams:?}"
                        );
                        let earners: HashSet<_> = earnings.iter().map(|e| e.earner_id).collect();
                        assert_eq!(
                            earners.len(),
                            earnings.len(),
                            "{case}: {source} paid an upline twice"
                        );

                        let below_top = engine
                            .get_member_info(*source)
                            .unwrap_or_else(|e| panic!("{case}: no member info for {source}: {e}"))
                            .streams
                            .iter()
                            .any(|seat| seat.position > 0);
                        if below_top && owners.contains(source) && !earnings.is_empty() {
                            reached += 1;
                        }
                    }
                }
            }
        }
    }
    eprintln!(
        "pays-once reach: {reached} sources below the top that also own a stream and paid, over {cases} cases"
    );
    assert!(
        reached > 0,
        "the generator never built the shape this test exists for"
    );
}
