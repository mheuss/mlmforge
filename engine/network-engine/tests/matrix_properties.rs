mod common;

use std::collections::HashSet;

use common::uuid_from_index;
use network_engine::config::matrix::SpilloverDirection;
use network_engine::tree::matrix::MatrixTree;
use proptest::prelude::*;
use uuid::Uuid;

proptest! {
    #[test]
    fn every_node_has_width_slots(width in 2u8..6, picks in placement_picks()) {
        let tree = build_placed_matrix_tree(width, &picks);
        let node_count = picks.len() + 1;
        for i in 0..node_count {
            let pos = tree.get_position(uuid_from_index(i)).unwrap();
            prop_assert_eq!(
                pos.downline_counts.len(),
                width as usize,
                "node {} should have {} slot entries",
                i,
                width
            );
        }
    }

    #[test]
    fn parent_child_consistency(width in 2u8..6, picks in placement_picks()) {
        let tree = build_placed_matrix_tree(width, &picks);
        let node_count = picks.len() + 1;
        for i in 0..node_count {
            let uid = uuid_from_index(i);
            let children = tree.get_children(uid).unwrap();
            for child in &children {
                let parent = tree.get_parent(child.user_id).unwrap();
                prop_assert_eq!(parent.unwrap().user_id, uid);
            }
        }
    }

    #[test]
    fn depth_consistency(width in 2u8..6, picks in placement_picks()) {
        let tree = build_placed_matrix_tree(width, &picks);
        let node_count = picks.len() + 1;
        for i in 0..node_count {
            let uid = uuid_from_index(i);
            let pos = tree.get_position(uid).unwrap();
            if let Some(parent_id) = pos.parent_user_id {
                let parent_pos = tree.get_position(parent_id).unwrap();
                prop_assert_eq!(pos.depth, parent_pos.depth + 1);
            } else {
                prop_assert_eq!(pos.depth, 0);
            }
        }
    }

    #[test]
    fn sponsor_independent_of_placement(width in 2u8..6, picks in placement_picks()) {
        let tree = build_placed_matrix_tree(width, &picks);
        let node_count = picks.len() + 1;
        for i in 1..node_count {
            let uid = uuid_from_index(i);
            let sponsor = tree.get_sponsor(uid).unwrap();
            let parent = tree.get_parent(uid).unwrap();
            prop_assert!(sponsor.is_some(), "non-root node must have sponsor");
            prop_assert!(parent.is_some(), "non-root node must have parent");
        }
    }

    #[test]
    fn max_children_never_exceeds_width(width in 2u8..6, picks in placement_picks()) {
        let tree = build_placed_matrix_tree(width, &picks);
        let node_count = picks.len() + 1;
        for i in 0..node_count {
            let children = tree.get_children(uuid_from_index(i)).unwrap();
            prop_assert!(
                children.len() <= width as usize,
                "node {} has {} children but width is {}",
                i,
                children.len(),
                width
            );
        }
    }

    #[test]
    fn branch_partitioning(width in 2u8..5, picks in placement_picks()) {
        let tree = build_placed_matrix_tree(width, &picks);
        let node_count = picks.len() + 1;
        for i in 0..node_count {
            let uid = uuid_from_index(i);
            let downline = tree.get_downline(uid, 0).unwrap();
            let mut branch_union = Vec::new();
            for pos in 0..width as usize {
                let branch = tree.get_branch(uid, pos).unwrap();
                branch_union.extend(branch.iter().map(|n| n.user_id));
            }
            prop_assert_eq!(
                downline.len(),
                branch_union.len(),
                "branch union should equal full downline for node {}",
                i
            );
        }
    }

    #[test]
    fn sponsor_consistency(width in 2u8..6, picks in placement_picks()) {
        let tree = build_placed_matrix_tree(width, &picks);
        let node_count = picks.len() + 1;
        for i in 1..node_count {
            let uid = uuid_from_index(i);
            let sponsor = tree.get_sponsor(uid).unwrap().unwrap();
            let sponsored = tree.get_sponsored(sponsor.user_id).unwrap();
            prop_assert!(
                sponsored.iter().any(|n| n.user_id == uid),
                "node {} should appear in sponsor's sponsored list",
                i
            );
        }
    }

    /// Property: Upline completeness.
    /// get_upline(node, 0) returns exactly `depth` nodes and ends at root.
    #[test]
    fn upline_completeness(width in 2u8..6, picks in placement_picks()) {
        let tree = build_placed_matrix_tree(width, &picks);
        let node_count = picks.len() + 1;
        for i in 0..node_count {
            let uid = uuid_from_index(i);
            let pos = tree.get_position(uid).unwrap();
            let upline = tree.get_upline(uid, 0).unwrap();

            prop_assert_eq!(
                upline.len(),
                pos.depth as usize,
                "Upline length should equal depth for node {}",
                uid
            );

            if !upline.is_empty() {
                let last = upline.last().unwrap();
                let last_parent = tree.get_parent(last.user_id).unwrap();
                prop_assert!(
                    last_parent.is_none(),
                    "Last node in upline should be root"
                );
            }
        }
    }

    /// Property: Downline containment.
    /// Every node in get_downline(user, 0) satisfies is_descendant_of.
    #[test]
    fn downline_containment(width in 2u8..6, picks in placement_picks()) {
        let tree = build_placed_matrix_tree(width, &picks);
        let node_count = picks.len() + 1;
        for i in 0..node_count {
            let uid = uuid_from_index(i);
            let downline = tree.get_downline(uid, 0).unwrap();

            for desc in &downline {
                prop_assert!(
                    tree.is_descendant_of(desc.user_id, uid).unwrap(),
                    "{} in downline of {} but is_descendant_of returned false",
                    desc.user_id,
                    uid
                );
            }
        }
    }

    /// Property: Count matches collection.
    /// count_downline equals get_downline.len() for any depth.
    #[test]
    fn count_matches_collection(
        width in 2u8..6,
        picks in placement_picks(),
        depth in 0u32..10,
    ) {
        let tree = build_placed_matrix_tree(width, &picks);
        let node_count = picks.len() + 1;
        for i in 0..node_count {
            let uid = uuid_from_index(i);
            let count = tree.count_downline(uid, depth).unwrap();
            let downline = tree.get_downline(uid, depth).unwrap();
            prop_assert_eq!(
                count,
                downline.len(),
                "count_downline != get_downline.len() for node {} at depth {}",
                uid,
                depth
            );
        }
    }
}

/// One placement choice per node after the root.
#[derive(Debug, Clone)]
struct PlacementPick {
    slot: usize,
    sponsor: usize,
    enrolled_at: i64,
}

fn placement_picks() -> impl Strategy<Value = Vec<PlacementPick>> {
    proptest::collection::vec(
        (0usize..10_000, 0usize..10_000, 0i64..50).prop_map(|(slot, sponsor, enrolled_at)| {
            PlacementPick {
                slot,
                sponsor,
                enrolled_at,
            }
        }),
        0..60,
    )
}

/// Every free (parent, slot) among the first `count` users.
fn open_slots(tree: &MatrixTree, count: usize) -> Vec<(Uuid, u8)> {
    let mut open = Vec::new();
    for i in 0..count {
        let parent = uuid_from_index(i);
        let taken: HashSet<usize> = tree
            .get_children(parent)
            .unwrap()
            .iter()
            .map(|c| tree.get_position(c.user_id).unwrap().position)
            .collect();
        for slot in 0..tree.width() {
            if !taken.contains(&(slot as usize)) {
                open.push((parent, slot));
            }
        }
    }
    open
}

/// Builds a matrix tree by explicit placement. Each node takes the open slot
/// its pick names, anywhere in the tree.
fn build_placed_matrix_tree(width: u8, picks: &[PlacementPick]) -> MatrixTree {
    let mut tree = MatrixTree::new(width, SpilloverDirection::BreadthFirst).unwrap();
    tree.add_root(uuid_from_index(0), 0).unwrap();
    for (i, pick) in picks.iter().enumerate() {
        let user = i + 1;
        let open = open_slots(&tree, user);
        let (parent, position) = open[pick.slot % open.len()];
        tree.add_node_at(
            uuid_from_index(user),
            uuid_from_index(pick.sponsor % user),
            parent,
            position,
            pick.enrolled_at,
        )
        .unwrap();
    }
    tree
}
