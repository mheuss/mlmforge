//! Ordered tree changes applied whole or not at all.

pub(crate) mod checks;
#[cfg(any(test, feature = "fault-injection"))]
pub mod fault;
#[cfg(not(any(test, feature = "fault-injection")))]
mod fault;
pub(crate) mod journal;
pub(crate) mod steps;
mod subtree;

use std::cell::Cell;

use serde::{Deserialize, Serialize};
use uuid::Uuid;

use super::error::TreeError;

use super::arena::Arena;
use super::node::NodeIndex;
use crate::snapshot::SnapshotConsistencyError;
use journal::{Journal, SlotEntry};

/// What the change-set code needs from one tree type.
pub(crate) trait ChangeTree {
    fn arena(&self) -> &Arena;
    fn arena_mut(&mut self) -> &mut Arena;
    /// Refuses a slot this tree type cannot give `parent` right now.
    fn check_slot(&self, parent: NodeIndex, position: Option<u8>) -> Result<(), StepRefusal>;
    /// Puts `child` in `parent`'s slot and sets `child.parent`.
    fn attach(
        &mut self,
        j: &mut Journal,
        child: NodeIndex,
        parent: NodeIndex,
        position: Option<u8>,
    );
    /// Takes `child` out of its parent's slot and clears `child.parent`.
    fn detach_from_parent(&mut self, j: &mut Journal, child: NodeIndex);
    /// The slot `child` holds under its parent.
    fn position_of(&self, child: NodeIndex) -> Option<u8>;
    /// The slot entry for `idx`, if this tree type keeps one.
    fn slot_entry(&self, idx: NodeIndex) -> Option<SlotEntry>;
    /// Writes back a slot entry the journal recorded.
    fn put_slot_entry(&mut self, idx: NodeIndex, entry: Option<SlotEntry>);
    /// Gives a new node an empty slot entry.
    fn add_slot_entry(&mut self, j: &mut Journal, idx: NodeIndex);
    /// Removes a tombstoned node's slot entry.
    fn remove_slot_entry(&mut self, j: &mut Journal, idx: NodeIndex);
    /// True when `parent`'s slot entry disagrees with its `children`, or holds one child twice.
    fn slot_conflict(&self, _parent: NodeIndex) -> bool {
        false
    }
    /// Validates the whole tree.
    fn validate(&self) -> Result<(), SnapshotConsistencyError>;
}

/// One decision in a change set.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum Step {
    PlaceRoot {
        user_id: Uuid,
        enrolled_at: i64,
    },
    Place {
        user_id: Uuid,
        parent_id: Uuid,
        #[serde(default)]
        position: Option<u8>,
        sponsor_id: Uuid,
        enrolled_at: i64,
    },
    Move {
        user_id: Uuid,
        parent_id: Uuid,
        #[serde(default)]
        position: Option<u8>,
    },
    DetachLeaf {
        user_id: Uuid,
    },
    DetachNode {
        user_id: Uuid,
    },
    DetachSubtree {
        user_id: Uuid,
        to_tank: bool,
    },
    SetSponsor {
        user_id: Uuid,
        sponsor_id: Uuid,
    },
}

/// The kind of a step.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum StepKind {
    PlaceRoot,
    Place,
    Move,
    DetachLeaf,
    DetachNode,
    DetachSubtree,
    SetSponsor,
}

impl std::fmt::Display for StepKind {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(match self {
            StepKind::PlaceRoot => "place_root",
            StepKind::Place => "place",
            StepKind::Move => "move",
            StepKind::DetachLeaf => "detach_leaf",
            StepKind::DetachNode => "detach_node",
            StepKind::DetachSubtree => "detach_subtree",
            StepKind::SetSponsor => "set_sponsor",
        })
    }
}

impl Step {
    /// The step's kind.
    pub fn kind(&self) -> StepKind {
        match self {
            Step::PlaceRoot { .. } => StepKind::PlaceRoot,
            Step::Place { .. } => StepKind::Place,
            Step::Move { .. } => StepKind::Move,
            Step::DetachLeaf { .. } => StepKind::DetachLeaf,
            Step::DetachNode { .. } => StepKind::DetachNode,
            Step::DetachSubtree { .. } => StepKind::DetachSubtree,
            Step::SetSponsor { .. } => StepKind::SetSponsor,
        }
    }
}

/// Why one step was refused.
#[derive(Debug, PartialEq, thiserror::Error)]
pub enum StepRefusal {
    #[error(transparent)]
    Tree(#[from] TreeError),
    #[error("this tree type needs a position under parent {0}")]
    PositionRequired(Uuid),
    #[error("this tree type takes no position, got {position} under parent {parent_id}")]
    PositionNotAllowed { parent_id: Uuid, position: u8 },
    #[error("cannot move user {user_id} under {parent_id}, which is inside its own subtree")]
    TargetInsideOwnSubtree { user_id: Uuid, parent_id: Uuid },
    #[error("cannot move the root {0}")]
    RootCannotMove(Uuid),
    #[error("cannot detach the root {0}")]
    RootCannotDetach(Uuid),
    #[error("the root {0} cannot take a sponsor")]
    RootCannotTakeSponsor(Uuid),
    #[error("user {0} cannot sponsor itself")]
    SponsorIsSelf(Uuid),
    #[error("sponsoring {user_id} by {sponsor_id} would make a sponsor cycle")]
    SponsorCycle { user_id: Uuid, sponsor_id: Uuid },
    #[error("cannot place user {0}, which an earlier step of this change set detached")]
    DetachedUserCannotBePlaced(Uuid),
}

impl StepRefusal {
    /// The wire code for a refusal that is not a `TreeError`.
    pub fn rule_code(&self) -> Option<&'static str> {
        match self {
            StepRefusal::Tree(_) => None,
            StepRefusal::PositionRequired(_) => Some("POSITION_REQUIRED"),
            StepRefusal::PositionNotAllowed { .. } => Some("POSITION_NOT_ALLOWED"),
            StepRefusal::TargetInsideOwnSubtree { .. } => Some("TARGET_INSIDE_OWN_SUBTREE"),
            StepRefusal::RootCannotMove(_) => Some("ROOT_CANNOT_MOVE"),
            StepRefusal::RootCannotDetach(_) => Some("ROOT_CANNOT_DETACH"),
            StepRefusal::RootCannotTakeSponsor(_) => Some("ROOT_CANNOT_TAKE_SPONSOR"),
            StepRefusal::SponsorIsSelf(_) => Some("SPONSOR_IS_SELF"),
            StepRefusal::SponsorCycle { .. } => Some("SPONSOR_CYCLE_WOULD_FORM"),
            StepRefusal::DetachedUserCannotBePlaced(_) => Some("DETACHED_USER_CANNOT_BE_PLACED"),
        }
    }
}

/// A final-state check, named in a refusal.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum FinalCheck {
    Orphan,
    Slot,
    SlotMap,
    Depth,
    DanglingSponsor,
}

impl std::fmt::Display for FinalCheck {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(match self {
            FinalCheck::Orphan => "orphan",
            FinalCheck::Slot => "slot",
            FinalCheck::SlotMap => "slot map",
            FinalCheck::Depth => "depth",
            FinalCheck::DanglingSponsor => "dangling sponsor",
        })
    }
}

/// Why a change set was refused or left the tree unusable.
#[derive(Debug, PartialEq, thiserror::Error)]
pub enum ChangeError {
    #[error("step {index} ({kind}) refused: {reason}")]
    StepRefused {
        index: usize,
        kind: StepKind,
        reason: StepRefusal,
    },
    #[error("the final state fails the {check} check for users {users:?}")]
    FinalStateRefused { check: FinalCheck, users: Vec<Uuid> },
    #[error("user {user_id} is left with no live sponsor after step {step_index}")]
    SponsorlessNonRoot { user_id: Uuid, step_index: usize },
    #[error(
        "the tree fails validation after restoring{}: {detail}{}",
        failed_step.map(|(i, k)| format!(" from step {i} ({k})")).unwrap_or_default(),
        refusal.as_ref().map(|r| format!(" while undoing: {r}")).unwrap_or_default()
    )]
    RestoreFailed {
        failed_step: Option<(usize, StepKind)>,
        refusal: Option<String>,
        detail: String,
    },
}

/// A live node a change set placed, or whose parent, slot or depth it changed.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct MovedNode {
    pub user_id: Uuid,
    pub parent_id: Uuid,
    pub position: Option<u8>,
    pub depth: u32,
}

/// One member of a detached subtree, read before its tombstone.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct DetachedMember {
    pub user_id: Uuid,
    pub sponsor_id: Option<Uuid>,
    pub enrolled_at: i64,
}

/// The members one `detach_subtree` step removed, in tombstone order.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct DetachedSubtree {
    pub step_index: usize,
    pub to_tank: bool,
    pub members: Vec<DetachedMember>,
}

/// What an applied change set did.
#[derive(Debug, Clone, PartialEq, Default, Serialize)]
pub struct ApplyResult {
    pub tombstoned: Vec<Uuid>,
    pub moved: Vec<MovedNode>,
    pub detached_subtrees: Vec<DetachedSubtree>,
}

/// One node in a `get_subtree` answer.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct SubtreeNode {
    pub user_id: Uuid,
    pub parent_id: Option<Uuid>,
    pub position: Option<u8>,
    pub depth: u32,
    pub sponsor_id: Option<Uuid>,
    pub enrolled_at: i64,
    pub sponsored: Vec<Uuid>,
}

/// Where a change set was when it stopped.
#[derive(Debug, Clone, Copy, PartialEq)]
pub enum Phase {
    Step(usize, StepKind),
    FinalChecks,
    Result,
    Restore,
}

impl std::fmt::Display for Phase {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Phase::Step(i, kind) => write!(f, "step {i} ({kind})"),
            Phase::FinalChecks => f.write_str("final checks"),
            Phase::Result => f.write_str("building the result"),
            Phase::Restore => f.write_str("restore"),
        }
    }
}

thread_local! {
    static IN_PROGRESS: Cell<Option<Phase>> = const { Cell::new(None) };
}

/// The phase the last change set on this thread was in, if it did not return.
pub fn phase_in_progress() -> Option<Phase> {
    IN_PROGRESS.with(|c| c.get())
}

fn enter(phase: Phase) {
    IN_PROGRESS.with(|c| c.set(Some(phase)));
}

#[derive(Clone, Copy, PartialEq)]
enum Effect {
    Apply,
    Check,
}

fn run<T: ChangeTree>(
    tree: &mut T,
    steps: &[Step],
    effect: Effect,
) -> Result<ApplyResult, ChangeError> {
    IN_PROGRESS.with(|c| c.set(None));
    let result = run_phases(tree, steps, effect);
    // A panic skips this line, so the phase stays set.
    IN_PROGRESS.with(|c| c.set(None));
    result
}

fn run_phases<T: ChangeTree>(
    tree: &mut T,
    steps: &[Step],
    effect: Effect,
) -> Result<ApplyResult, ChangeError> {
    let mut j = Journal::start(tree.arena());
    let mut p = steps::Progress::default();
    let mut outcome = Ok(());
    for (i, step) in steps.iter().enumerate() {
        enter(Phase::Step(i, step.kind()));
        fault::before_step(i);
        if let Err(reason) = steps::run_step(tree, &mut j, &mut p, i, step) {
            outcome = Err(ChangeError::StepRefused {
                index: i,
                kind: step.kind(),
                reason,
            });
            break;
        }
    }
    let outcome = outcome.and_then(|()| {
        enter(Phase::FinalChecks);
        steps::recompute_depths(tree, &mut j, &p);
        checks::final_checks(tree, &j, &p)
    });
    match outcome {
        Ok(()) if effect == Effect::Apply => {
            enter(Phase::Result);
            Ok(ApplyResult {
                tombstoned: p.tombstoned.clone(),
                moved: steps::moved_nodes(tree, &j, &p),
                detached_subtrees: p.detached.clone(),
            })
        }
        Ok(()) => {
            restore(tree, j, None, None)?;
            Ok(ApplyResult::default())
        }
        Err(e) => {
            let failed_step = match &e {
                ChangeError::StepRefused { index, kind, .. } => Some((*index, *kind)),
                _ => None,
            };
            restore(tree, j, failed_step, Some(e.to_string()))?;
            Err(e)
        }
    }
}

fn restore<T: ChangeTree>(
    tree: &mut T,
    j: Journal,
    failed_step: Option<(usize, StepKind)>,
    refusal: Option<String>,
) -> Result<(), ChangeError> {
    enter(Phase::Restore);
    j.restore(tree);
    if fault::restore_fails() {
        return Err(ChangeError::RestoreFailed {
            failed_step,
            refusal,
            detail: "injected restore failure".into(),
        });
    }
    tree.validate().map_err(|e| ChangeError::RestoreFailed {
        failed_step,
        refusal,
        detail: e.to_string(),
    })
}

/// Change-set operations every tree type offers.
pub trait ChangeSets {
    /// Applies `steps` whole, or refuses and leaves the tree as it was.
    fn apply_change(&mut self, steps: &[Step]) -> Result<ApplyResult, ChangeError>;
    /// Answers as `apply_change` would, and leaves the tree as it was.
    fn check_change(&mut self, steps: &[Step]) -> Result<(), ChangeError>;
    /// Every node in `user_id`'s subtree, breadth-first, children in order.
    fn get_subtree(&self, user_id: Uuid) -> Result<Vec<SubtreeNode>, TreeError>;
}

macro_rules! impl_change_sets {
    ($t:ty) => {
        impl ChangeSets for $t {
            fn apply_change(&mut self, steps: &[Step]) -> Result<ApplyResult, ChangeError> {
                run(self, steps, Effect::Apply)
            }
            fn check_change(&mut self, steps: &[Step]) -> Result<(), ChangeError> {
                run(self, steps, Effect::Check).map(|_| ())
            }
            fn get_subtree(&self, user_id: Uuid) -> Result<Vec<SubtreeNode>, TreeError> {
                subtree::subtree(self, user_id)
            }
        }
    };
}

impl_change_sets!(super::unilevel::UnilevelTree);
impl_change_sets!(super::binary::BinaryTree);
impl_change_sets!(super::matrix::MatrixTree);

#[cfg(test)]
mod tests {
    use super::*;
    use crate::tree::test_helpers::test_uuid;

    #[test]
    fn steps_read_the_wire_shape() {
        let json = format!(
            r#"[{{"kind":"place_root","user_id":"{a}","enrolled_at":1}},
               {{"kind":"place","user_id":"{b}","parent_id":"{a}","position":0,"sponsor_id":"{a}","enrolled_at":2}},
               {{"kind":"place","user_id":"{c}","parent_id":"{a}","sponsor_id":"{a}","enrolled_at":3}},
               {{"kind":"move","user_id":"{b}","parent_id":"{c}","position":null}},
               {{"kind":"detach_leaf","user_id":"{b}"}},
               {{"kind":"detach_node","user_id":"{b}"}},
               {{"kind":"detach_subtree","user_id":"{b}","to_tank":true}},
               {{"kind":"set_sponsor","user_id":"{b}","sponsor_id":"{c}"}}]"#,
            a = test_uuid(1),
            b = test_uuid(2),
            c = test_uuid(3)
        );
        let steps: Vec<Step> = serde_json::from_str(&json).unwrap();
        assert_eq!(steps.len(), 8);
        assert_eq!(
            steps.iter().map(Step::kind).collect::<Vec<_>>(),
            vec![
                StepKind::PlaceRoot,
                StepKind::Place,
                StepKind::Place,
                StepKind::Move,
                StepKind::DetachLeaf,
                StepKind::DetachNode,
                StepKind::DetachSubtree,
                StepKind::SetSponsor,
            ]
        );
        assert!(matches!(steps[2], Step::Place { position: None, .. }));
        let (a, b, c) = (test_uuid(1), test_uuid(2), test_uuid(3));
        assert_eq!(
            steps[1],
            Step::Place {
                user_id: b,
                parent_id: a,
                position: Some(0),
                sponsor_id: a,
                enrolled_at: 2
            }
        );
        assert_eq!(
            steps[0],
            Step::PlaceRoot {
                user_id: a,
                enrolled_at: 1
            }
        );
        assert_eq!(
            steps[3],
            Step::Move {
                user_id: b,
                parent_id: c,
                position: None
            }
        );
        assert_eq!(
            steps[6],
            Step::DetachSubtree {
                user_id: b,
                to_tank: true
            }
        );
        assert_eq!(
            steps[7],
            Step::SetSponsor {
                user_id: b,
                sponsor_id: c
            }
        );
    }

    #[test]
    fn each_rule_refusal_has_its_own_wire_code() {
        let u = test_uuid(1);
        let codes: Vec<&str> = [
            StepRefusal::PositionRequired(u),
            StepRefusal::PositionNotAllowed {
                parent_id: u,
                position: 0,
            },
            StepRefusal::TargetInsideOwnSubtree {
                user_id: u,
                parent_id: u,
            },
            StepRefusal::RootCannotMove(u),
            StepRefusal::RootCannotDetach(u),
            StepRefusal::RootCannotTakeSponsor(u),
            StepRefusal::SponsorIsSelf(u),
            StepRefusal::SponsorCycle {
                user_id: u,
                sponsor_id: u,
            },
            StepRefusal::DetachedUserCannotBePlaced(u),
        ]
        .iter()
        .map(|r| r.rule_code().unwrap())
        .collect();
        assert_eq!(
            codes,
            [
                "POSITION_REQUIRED",
                "POSITION_NOT_ALLOWED",
                "TARGET_INSIDE_OWN_SUBTREE",
                "ROOT_CANNOT_MOVE",
                "ROOT_CANNOT_DETACH",
                "ROOT_CANNOT_TAKE_SPONSOR",
                "SPONSOR_IS_SELF",
                "SPONSOR_CYCLE_WOULD_FORM",
                "DETACHED_USER_CANNOT_BE_PLACED",
            ]
        );
        assert_eq!(StepRefusal::Tree(TreeError::NilUserId).rule_code(), None);
    }

    #[test]
    fn step_kind_displays_its_wire_name() {
        assert_eq!(StepKind::DetachSubtree.to_string(), "detach_subtree");
        assert_eq!(StepKind::SetSponsor.to_string(), "set_sponsor");
    }

    #[test]
    fn an_unknown_kind_is_refused() {
        let json = format!(r#"[{{"kind":"teleport","user_id":"{}"}}]"#, test_uuid(1));
        assert!(serde_json::from_str::<Vec<Step>>(&json).is_err());
    }

    #[test]
    fn apply_result_writes_the_wire_shape() {
        let r = ApplyResult {
            tombstoned: vec![test_uuid(2)],
            moved: vec![MovedNode {
                user_id: test_uuid(3),
                parent_id: test_uuid(1),
                position: Some(0),
                depth: 1,
            }],
            detached_subtrees: vec![DetachedSubtree {
                step_index: 0,
                to_tank: true,
                members: vec![DetachedMember {
                    user_id: test_uuid(2),
                    sponsor_id: Some(test_uuid(1)),
                    enrolled_at: 5,
                }],
            }],
        };
        let v = serde_json::to_value(&r).unwrap();
        assert_eq!(v["moved"][0]["position"], 0);
        assert_eq!(v["detached_subtrees"][0]["members"][0]["enrolled_at"], 5);
        assert_eq!(v["tombstoned"][0], test_uuid(2).to_string());
    }

    use crate::test_support::change_set::ChangeSetBuilder;
    use crate::tree::binary::BinaryTree;
    use crate::tree::matrix::MatrixTree;
    use crate::tree::unilevel::UnilevelTree;

    fn u(n: u8) -> Uuid {
        test_uuid(n)
    }

    fn put(n: u8, parent: u8, position: Option<u8>, sponsor: u8) -> Step {
        Step::Place {
            user_id: u(n),
            parent_id: u(parent),
            position,
            sponsor_id: u(sponsor),
            enrolled_at: n as i64,
        }
    }

    fn valid_steps(slots: bool) -> Vec<Step> {
        let pos = |p: u8| slots.then_some(p);
        vec![
            put(2, 1, pos(0), 1),
            put(3, 1, pos(1), 1),
            put(4, 2, pos(0), 2),
            Step::Move {
                user_id: u(4),
                parent_id: u(3),
                position: pos(0),
            },
            Step::SetSponsor {
                user_id: u(4),
                sponsor_id: u(3),
            },
            Step::DetachLeaf { user_id: u(2) },
        ]
    }

    fn refused_at(k: usize, slots: bool) -> Vec<Step> {
        let mut steps = valid_steps(slots);
        steps[k] = put(9, 99, slots.then_some(0), 1);
        steps
    }

    fn rooted<T: ChangeSets>(mut tree: T) -> T {
        tree.apply_change(&[Step::PlaceRoot {
            user_id: u(1),
            enrolled_at: 1,
        }])
        .unwrap();
        tree
    }

    fn uni() -> UnilevelTree {
        rooted(UnilevelTree::new())
    }

    fn bin() -> BinaryTree {
        rooted(BinaryTree::new())
    }

    fn mat() -> MatrixTree {
        rooted(MatrixTree::new(2).unwrap())
    }

    fn snapshot<T: serde::Serialize>(tree: &T) -> serde_json::Value {
        serde_json::to_value(tree).unwrap()
    }

    fn orphan_case() -> (UnilevelTree, Vec<Step>) {
        let mut tree = uni();
        tree.apply_change(&[put(2, 1, None, 1), put(4, 2, None, 1)])
            .unwrap();
        (tree, vec![Step::DetachNode { user_id: u(2) }])
    }

    fn refusal_at_each_step<T: ChangeSets + serde::Serialize>(fresh: fn() -> T, slots: bool) {
        for k in 0..6 {
            let mut tree = fresh();
            let before = snapshot(&tree);
            let err = tree.apply_change(&refused_at(k, slots)).unwrap_err();
            assert!(
                matches!(
                    &err,
                    ChangeError::StepRefused {
                        index,
                        reason: StepRefusal::Tree(TreeError::UserNotFound(missing)),
                        ..
                    } if *index == k && *missing == u(99)
                ),
                "step {k}: {err:?}"
            );
            assert_eq!(snapshot(&tree), before, "step {k}");
        }
    }

    #[test]
    fn a_refusal_at_any_step_leaves_the_tree_unchanged() {
        refusal_at_each_step(uni, false);
        refusal_at_each_step(bin, true);
        refusal_at_each_step(mat, true);
    }

    #[test]
    fn a_final_state_refusal_leaves_the_tree_unchanged() {
        let (mut tree, steps) = orphan_case();
        let before = snapshot(&tree);
        assert_eq!(
            tree.apply_change(&steps),
            Err(ChangeError::FinalStateRefused {
                check: FinalCheck::Orphan,
                users: vec![u(4)]
            })
        );
        assert_eq!(snapshot(&tree), before);
    }

    fn check_leaves_unchanged<T: ChangeSets + serde::Serialize>(fresh: fn() -> T, slots: bool) {
        let mut tree = fresh();
        let pos = |p: u8| slots.then_some(p);
        tree.apply_change(&[put(5, 1, pos(0), 1), put(6, 1, pos(1), 1)])
            .unwrap();
        tree.apply_change(&[
            Step::DetachLeaf { user_id: u(6) },
            Step::DetachLeaf { user_id: u(5) },
        ])
        .unwrap();
        let before = snapshot(&tree);
        assert_eq!(tree.check_change(&valid_steps(slots)), Ok(()));
        assert_eq!(snapshot(&tree), before);
    }

    #[test]
    fn check_change_never_changes_the_tree() {
        check_leaves_unchanged(uni, false);
        check_leaves_unchanged(bin, true);
        check_leaves_unchanged(mat, true);
    }

    #[test]
    fn apply_change_returns_tombstones_moves_and_detached_subtrees() {
        let mut tree = mat();
        tree.apply_change(&[
            put(2, 1, Some(0), 1),
            put(3, 1, Some(1), 2),
            put(4, 2, Some(0), 1),
        ])
        .unwrap();
        let result = tree
            .apply_change(
                &ChangeSetBuilder::new()
                    .detach_subtree(u(2), true)
                    .set_sponsor(u(3), u(1))
                    .move_to(u(3), u(1), Some(0))
                    .build(),
            )
            .unwrap();
        let member = |n: u8| DetachedMember {
            user_id: u(n),
            sponsor_id: Some(u(1)),
            enrolled_at: n as i64,
        };
        assert_eq!(
            result,
            ApplyResult {
                tombstoned: vec![u(4), u(2)],
                moved: vec![MovedNode {
                    user_id: u(3),
                    parent_id: u(1),
                    position: Some(0),
                    depth: 1,
                }],
                detached_subtrees: vec![DetachedSubtree {
                    step_index: 0,
                    to_tank: true,
                    members: vec![member(4), member(2)],
                }],
            }
        );
    }

    #[test]
    fn apply_change_reports_nodes_placed_in_the_same_set() {
        let mut tree = mat();
        tree.apply_change(&[
            put(2, 1, Some(0), 1),
            put(3, 1, Some(1), 1),
            put(4, 3, Some(0), 1),
        ])
        .unwrap();
        let moved = |n: u8, parent: u8, position: u8, depth: u32| MovedNode {
            user_id: u(n),
            parent_id: u(parent),
            position: Some(position),
            depth,
        };

        let result = tree
            .apply_change(&[
                put(5, 2, Some(0), 1),
                Step::Move {
                    user_id: u(2),
                    parent_id: u(4),
                    position: Some(0),
                },
            ])
            .unwrap();
        assert_eq!(result.moved, vec![moved(2, 4, 0, 3), moved(5, 2, 0, 4)]);

        let result = tree
            .apply_change(&[Step::DetachLeaf { user_id: u(5) }, put(6, 3, Some(1), 1)])
            .unwrap();
        assert_eq!(result.tombstoned, vec![u(5)]);
        assert_eq!(result.moved, vec![moved(6, 3, 1, 2)]);
    }

    fn detach_kinds(user_id: Uuid) -> [Step; 4] {
        [
            Step::DetachLeaf { user_id },
            Step::DetachNode { user_id },
            Step::DetachSubtree {
                user_id,
                to_tank: false,
            },
            Step::DetachSubtree {
                user_id,
                to_tank: true,
            },
        ]
    }

    fn refuses_to_place_detached<T: ChangeSets + serde::Serialize>(
        tree: &mut T,
        steps: &[Step],
        index: usize,
        n: u8,
    ) {
        let refusal = || ChangeError::StepRefused {
            index,
            kind: StepKind::Place,
            reason: StepRefusal::DetachedUserCannotBePlaced(u(n)),
        };
        let before = snapshot(tree);
        assert_eq!(tree.check_change(steps), Err(refusal()), "{steps:?}");
        assert_eq!(snapshot(tree), before, "after check_change {steps:?}");
        assert_eq!(tree.apply_change(steps), Err(refusal()), "{steps:?}");
        assert_eq!(snapshot(tree), before, "after apply_change {steps:?}");
    }

    fn place_after_each_detach_kind<T: ChangeSets + serde::Serialize>(
        fresh: fn() -> T,
        slots: bool,
    ) {
        let place_two = || put(2, 1, slots.then_some(0), 1);
        for detach in detach_kinds(u(2)) {
            let mut tree = fresh();
            refuses_to_place_detached(&mut tree, &[place_two(), detach.clone(), place_two()], 2, 2);
            tree.apply_change(&[place_two()]).unwrap();
            refuses_to_place_detached(&mut tree, &[detach, place_two()], 1, 2);
        }
    }

    #[test]
    fn place_refuses_a_user_an_earlier_step_detached() {
        place_after_each_detach_kind(uni, false);
        place_after_each_detach_kind(bin, true);
        place_after_each_detach_kind(mat, true);
    }

    fn place_of_a_detached_descendant<T: ChangeSets + serde::Serialize>(
        fresh: fn() -> T,
        slots: bool,
    ) {
        let pos = |p: u8| slots.then_some(p);
        for to_tank in [false, true] {
            let mut tree = fresh();
            tree.apply_change(&[put(2, 1, pos(0), 1), put(4, 2, pos(0), 1)])
                .unwrap();
            let detach = Step::DetachSubtree {
                user_id: u(2),
                to_tank,
            };
            refuses_to_place_detached(&mut tree, &[detach, put(4, 1, pos(0), 1)], 1, 4);
        }
    }

    #[test]
    fn place_refuses_a_descendant_of_a_subtree_an_earlier_step_detached() {
        place_of_a_detached_descendant(uni, false);
        place_of_a_detached_descendant(bin, true);
        place_of_a_detached_descendant(mat, true);
    }

    #[test]
    fn place_names_the_detached_user_before_the_missing_parent() {
        let mut tree = uni();
        tree.apply_change(&[put(2, 1, None, 1)]).unwrap();
        refuses_to_place_detached(
            &mut tree,
            &[Step::DetachLeaf { user_id: u(2) }, put(2, 99, None, 1)],
            1,
            2,
        );
    }

    fn place_in_a_later_set<T: ChangeSets>(fresh: fn() -> T, slots: bool) {
        let place_two = || put(2, 1, slots.then_some(0), 1);
        for detach in detach_kinds(u(2)) {
            let mut tree = fresh();
            tree.apply_change(&[place_two()]).unwrap();
            let detached = tree.apply_change(std::slice::from_ref(&detach)).unwrap();
            assert_eq!(detached.tombstoned, vec![u(2)], "{detach:?}");

            let placed = tree.apply_change(&[place_two()]).unwrap();

            assert!(placed.tombstoned.is_empty(), "{detach:?}: {placed:?}");
            assert_eq!(
                placed.moved.iter().map(|m| m.user_id).collect::<Vec<_>>(),
                vec![u(2)],
                "{detach:?}"
            );
        }
    }

    #[test]
    fn place_accepts_a_user_an_earlier_change_set_detached() {
        place_in_a_later_set(uni, false);
        place_in_a_later_set(bin, true);
        place_in_a_later_set(mat, true);
    }

    #[test]
    fn place_root_of_a_detached_user_is_refused_for_the_existing_root() {
        let mut tree = uni();
        tree.apply_change(&[put(2, 1, None, 1)]).unwrap();
        assert_eq!(
            tree.apply_change(&[
                Step::DetachLeaf { user_id: u(2) },
                Step::PlaceRoot {
                    user_id: u(2),
                    enrolled_at: 2,
                },
            ]),
            Err(ChangeError::StepRefused {
                index: 1,
                kind: StepKind::PlaceRoot,
                reason: StepRefusal::Tree(TreeError::RootAlreadyExists),
            })
        );
    }

    #[test]
    fn a_failed_restore_reports_restore_failed() {
        let mut tree = uni();
        fault::fail_restore(true);
        let result = tree.apply_change(&refused_at(1, false));
        fault::fail_restore(false);
        assert!(
            matches!(
                result,
                Err(ChangeError::RestoreFailed {
                    failed_step: Some((1, StepKind::Place)),
                    ..
                })
            ),
            "{result:?}"
        );
    }

    #[test]
    fn a_panic_leaves_the_phase_readable() {
        let mut tree = uni();
        fault::panic_at_step(Some(2));
        let outcome = std::panic::catch_unwind(std::panic::AssertUnwindSafe(|| {
            tree.apply_change(&valid_steps(false))
        }));
        fault::panic_at_step(None);
        assert!(outcome.is_err());
        assert_eq!(phase_in_progress(), Some(Phase::Step(2, StepKind::Place)));
    }

    #[test]
    fn a_panic_leaves_the_tree_as_the_steps_left_it() {
        for k in 1..=3 {
            let mut tree = uni();
            let before = snapshot(&tree);
            fault::panic_at_step(Some(k));
            let outcome = std::panic::catch_unwind(std::panic::AssertUnwindSafe(|| {
                tree.apply_change(&valid_steps(false))
            }));
            fault::panic_at_step(None);
            assert!(outcome.is_err(), "k {k}");
            assert_ne!(
                snapshot(&tree),
                before,
                "k {k}: expected the panic to leave the tree unrestored; it equals the snapshot taken before"
            );
            assert!(
                tree.get_parent(u(2)).is_ok(),
                "k {k}: expected user 2 to stay placed after the panic"
            );
        }
    }

    #[test]
    fn a_returned_change_set_clears_the_phase() {
        let mut tree = uni();
        tree.apply_change(&valid_steps(false)).unwrap();
        assert_eq!(phase_in_progress(), None);
        let mut tree = uni();
        tree.apply_change(&refused_at(3, false)).unwrap_err();
        assert_eq!(phase_in_progress(), None);
        let mut tree = uni();
        tree.check_change(&valid_steps(false)).unwrap();
        assert_eq!(phase_in_progress(), None);
    }

    fn same_refusal<T: ChangeSets>(fresh: fn() -> T, slots: bool) {
        for k in 0..6 {
            let steps = refused_at(k, slots);
            assert_eq!(
                fresh().check_change(&steps),
                fresh().apply_change(&steps).map(|_| ()),
                "step {k}"
            );
        }
    }

    #[test]
    fn check_and_apply_give_the_same_refusal() {
        same_refusal(uni, false);
        same_refusal(bin, true);
        same_refusal(mat, true);
        let (mut checked, steps) = orphan_case();
        let (mut applied, _) = orphan_case();
        assert_eq!(
            checked.check_change(&steps),
            applied.apply_change(&steps).map(|_| ())
        );
    }

    fn with_bad_depth_off_the_path() -> UnilevelTree {
        let mut tree = uni();
        tree.apply_change(&[put(7, 1, None, 1)]).unwrap();
        let seven = tree.arena().index[&u(7)];
        tree.arena_mut().nodes[seven.0].depth = 9;
        tree
    }

    #[test]
    fn a_refused_change_on_an_invalid_tree_reports_restore_failed() {
        let result = with_bad_depth_off_the_path().apply_change(&refused_at(0, false));
        let refused = ChangeError::StepRefused {
            index: 0,
            kind: StepKind::Place,
            reason: StepRefusal::Tree(TreeError::UserNotFound(u(99))),
        };
        let Err(ChangeError::RestoreFailed {
            failed_step,
            refusal,
            detail,
        }) = &result
        else {
            panic!("expected RestoreFailed, got {result:?}");
        };
        assert_eq!(*failed_step, Some((0, StepKind::Place)));
        assert_eq!(refusal.as_deref(), Some(refused.to_string().as_str()));
        assert!(!detail.is_empty());
    }

    #[test]
    fn a_passing_check_on_an_invalid_tree_reports_restore_failed() {
        assert!(
            with_bad_depth_off_the_path()
                .apply_change(&valid_steps(false))
                .is_ok()
        );
        let result = with_bad_depth_off_the_path().check_change(&valid_steps(false));
        assert!(
            matches!(
                &result,
                Err(ChangeError::RestoreFailed {
                    failed_step: None,
                    refusal: None,
                    ..
                })
            ),
            "{result:?}"
        );
    }

    fn with_a_sponsorless_node_off_the_path() -> UnilevelTree {
        let mut tree = uni();
        tree.apply_change(&[put(7, 1, None, 1)]).unwrap();
        let seven = tree.arena().index[&u(7)];
        let root = tree.arena().index[&u(1)];
        tree.arena_mut().nodes[seven.0].sponsor = None;
        tree.arena_mut().nodes[root.0].sponsored.clear();
        tree
    }

    fn sponsorless_seven(tree: &UnilevelTree) -> String {
        SnapshotConsistencyError::SponsorlessNodeNotRoot {
            slot: tree.arena().index[&u(7)].0,
            user_id: u(7),
            root: tree.arena().index[&u(1)].0,
        }
        .to_string()
    }

    #[test]
    fn a_refused_change_on_a_tree_with_a_sponsorless_node_reports_restore_failed() {
        let mut tree = with_a_sponsorless_node_off_the_path();
        let detail = sponsorless_seven(&tree);
        let refused = ChangeError::StepRefused {
            index: 0,
            kind: StepKind::Place,
            reason: StepRefusal::Tree(TreeError::UserNotFound(u(99))),
        };

        assert_eq!(
            tree.apply_change(&refused_at(0, false)),
            Err(ChangeError::RestoreFailed {
                failed_step: Some((0, StepKind::Place)),
                refusal: Some(refused.to_string()),
                detail,
            })
        );
    }

    #[test]
    fn a_passing_check_on_a_tree_with_a_sponsorless_node_reports_restore_failed() {
        assert!(
            with_a_sponsorless_node_off_the_path()
                .apply_change(&valid_steps(false))
                .is_ok()
        );
        let mut tree = with_a_sponsorless_node_off_the_path();
        let detail = sponsorless_seven(&tree);

        assert_eq!(
            tree.check_change(&valid_steps(false)),
            Err(ChangeError::RestoreFailed {
                failed_step: None,
                refusal: None,
                detail,
            })
        );
    }

    #[test]
    fn restore_failed_reads_as_what_was_observed() {
        let undoing = ChangeError::RestoreFailed {
            failed_step: Some((2, StepKind::Place)),
            refusal: Some("the refusal".into()),
            detail: "the detail".into(),
        };
        assert_eq!(
            undoing.to_string(),
            "the tree fails validation after restoring from step 2 (place): the detail while undoing: the refusal"
        );
        let checked = ChangeError::RestoreFailed {
            failed_step: None,
            refusal: None,
            detail: "the detail".into(),
        };
        assert_eq!(
            checked.to_string(),
            "the tree fails validation after restoring: the detail"
        );
    }

    #[test]
    fn the_result_phase_reads_as_building_the_result() {
        assert_eq!(Phase::Result.to_string(), "building the result");
    }

    use proptest::prelude::*;
    use proptest::strategy::ValueTree;
    use proptest::test_runner::TestRunner;

    fn any_user(n: u8) -> impl Strategy<Value = Uuid> {
        prop_oneof![
            9 => (1..=n).prop_map(u),
            1 => (1..=n + 3).prop_map(u)
        ]
    }

    fn open_parent(n: u8, w: u8) -> impl Strategy<Value = Uuid> {
        let first_open = n.saturating_sub(2) / w + 1;
        prop_oneof![3 => (first_open..=n).prop_map(u), 1 => any_user(n)]
    }

    fn new_user(n: u8) -> impl Strategy<Value = Uuid> {
        prop_oneof![4 => (n + 1..=n + 3).prop_map(u), 1 => (1..=n + 3).prop_map(u)]
    }

    fn any_position(w: u8, slots: bool) -> BoxedStrategy<Option<u8>> {
        if slots {
            prop_oneof![1 => Just(None), 6 => (0..w).prop_map(Some), 1 => Just(Some(w))].boxed()
        } else {
            prop_oneof![3 => Just(None), 1 => Just(Some(0))].boxed()
        }
    }

    fn any_step(n: u8, w: u8, slots: bool) -> impl Strategy<Value = Step> {
        let user = move || any_user(n);
        let pos = move || any_position(w, slots);
        prop_oneof![
            1 => user().prop_map(|user_id| Step::PlaceRoot {
                user_id,
                enrolled_at: 0
            }),
            4 => (new_user(n), open_parent(n, w), pos(), user()).prop_map(
                |(user_id, parent_id, position, sponsor_id)| Step::Place {
                    user_id,
                    parent_id,
                    position,
                    sponsor_id,
                    enrolled_at: 0,
                }
            ),
            3 => (user(), open_parent(n, w), pos()).prop_map(|(user_id, parent_id, position)| Step::Move {
                user_id,
                parent_id,
                position
            }),
            2 => user().prop_map(|user_id| Step::DetachLeaf { user_id }),
            1 => user().prop_map(|user_id| Step::DetachNode { user_id }),
            1 => (user(), any::<bool>())
                .prop_map(|(user_id, to_tank)| Step::DetachSubtree { user_id, to_tank }),
            3 => (user(), user()).prop_map(|(user_id, sponsor_id)| Step::SetSponsor {
                user_id,
                sponsor_id
            }),
        ]
    }

    fn stamped(mut steps: Vec<Step>) -> Vec<Step> {
        for (i, step) in steps.iter_mut().enumerate() {
            if let Step::PlaceRoot { enrolled_at, .. } | Step::Place { enrolled_at, .. } = step {
                *enrolled_at = 1000 + i as i64;
            }
        }
        steps
    }

    fn pool_fields(step: &mut Step) -> Vec<&mut Uuid> {
        match step {
            Step::PlaceRoot { .. } => vec![],
            Step::Place {
                parent_id,
                sponsor_id,
                ..
            } => vec![parent_id, sponsor_id],
            Step::Move {
                user_id, parent_id, ..
            } => vec![user_id, parent_id],
            Step::DetachLeaf { user_id }
            | Step::DetachNode { user_id }
            | Step::DetachSubtree { user_id, .. } => vec![user_id],
            Step::SetSponsor {
                user_id,
                sponsor_id,
            } => vec![user_id, sponsor_id],
        }
    }

    type PoolPicks = (Option<u8>, Option<u8>, Option<u8>);

    fn with_pool(drawn: Vec<(Step, PoolPicks)>) -> Vec<Step> {
        let mut pool: Vec<Uuid> = Vec::new();
        let mut detached: Vec<Uuid> = Vec::new();
        drawn
            .into_iter()
            .map(|(mut step, (first, second, again))| {
                if !pool.is_empty() {
                    for (field, pick) in pool_fields(&mut step).into_iter().zip([first, second]) {
                        if let Some(i) = pick {
                            *field = pool[i as usize % pool.len()];
                        }
                    }
                }
                if let (Step::Place { user_id, .. }, Some(i)) = (&mut step, again) {
                    if !detached.is_empty() {
                        *user_id = detached[i as usize % detached.len()];
                    }
                }
                match &step {
                    Step::PlaceRoot { user_id, .. } | Step::Place { user_id, .. } => {
                        if !pool.contains(user_id) {
                            pool.push(*user_id);
                        }
                    }
                    Step::DetachLeaf { user_id }
                    | Step::DetachNode { user_id }
                    | Step::DetachSubtree { user_id, .. } => {
                        pool.retain(|p| p != user_id);
                        detached.push(*user_id);
                    }
                    Step::Move { .. } | Step::SetSponsor { .. } => {}
                }
                step
            })
            .collect()
    }

    fn acts_on_same_set_user(steps: &[Step]) -> Vec<bool> {
        let mut placed: Vec<Uuid> = Vec::new();
        steps
            .iter()
            .map(|step| {
                let mut probe = step.clone();
                let hit = pool_fields(&mut probe)
                    .into_iter()
                    .any(|f| placed.contains(f));
                if let Step::PlaceRoot { user_id, .. } | Step::Place { user_id, .. } = step {
                    placed.push(*user_id);
                }
                hit
            })
            .collect()
    }

    fn change_set(w: u8, slots: bool) -> impl Strategy<Value = (u8, Vec<Step>)> {
        let pick = || proptest::option::weighted(0.4, any::<u8>());
        let again = || proptest::option::weighted(0.2, any::<u8>());
        (1u8..=40).prop_flat_map(move |n| {
            (
                Just(n),
                proptest::collection::vec(
                    (any_step(n, w, slots), (pick(), pick(), again())),
                    1..=8,
                )
                .prop_map(with_pool)
                .prop_map(stamped),
            )
        })
    }

    fn complete_tree_steps(n: u8, w: u8, slots: bool) -> Vec<Step> {
        let mut steps = vec![Step::PlaceRoot {
            user_id: u(1),
            enrolled_at: 1,
        }];
        for k in 2..=n {
            let parent = (k - 2) / w + 1;
            steps.push(put(k, parent, slots.then_some((k - 2) % w), parent));
        }
        steps
    }

    fn label(e: &ChangeError) -> String {
        let head = |debug: String| {
            debug
                .split(['(', ' ', '{'])
                .next()
                .unwrap_or_default()
                .to_string()
        };
        match e {
            ChangeError::StepRefused {
                reason: StepRefusal::Tree(t),
                ..
            } => format!("tree {}", head(format!("{t:?}"))),
            ChangeError::StepRefused { reason, .. } => head(format!("{reason:?}")),
            ChangeError::FinalStateRefused { check, .. } => format!("final {check}"),
            ChangeError::SponsorlessNonRoot { .. } => "sponsorless".to_string(),
            ChangeError::RestoreFailed { .. } => "restore failed".to_string(),
        }
    }

    const EVERY_TREE_REFUSES: &[&str] = &[
        "tree UserNotFound",
        "tree SponsorNotFound",
        "tree UserAlreadyExists",
        "tree RootAlreadyExists",
        "tree HasChildren",
        "RootCannotMove",
        "RootCannotDetach",
        "RootCannotTakeSponsor",
        "SponsorIsSelf",
        "SponsorCycle",
        "TargetInsideOwnSubtree",
        "DetachedUserCannotBePlaced",
        "final orphan",
        "sponsorless",
    ];
    const SLOTTED_TREES_REFUSE: &[&str] = &[
        "PositionRequired",
        "tree PositionBeyondWidth",
        "tree PositionOccupied",
    ];
    const UNILEVEL_REFUSES: &[&str] = &["PositionNotAllowed"];

    macro_rules! change_set_properties {
        ($name:ident, $ty:ty, $fresh:expr, $w:expr, $slots:expr) => {
            mod $name {
                use super::*;

                const W: u8 = $w;
                const SLOTS: bool = $slots;

                fn built_tree(n: u8) -> $ty {
                    let mut tree = $fresh;
                    tree.apply_change(&complete_tree_steps(n, W, SLOTS))
                        .expect("the complete tree is accepted");
                    tree
                }

                proptest! {
                    #![proptest_config(ProptestConfig::with_cases(256))]

                    #[test]
                    fn a_change_set_is_kept_whole_or_not_at_all((n, steps) in change_set(W, SLOTS)) {
                        let mut tree = built_tree(n);
                        let before = snapshot(&tree);
                        match tree.apply_change(&steps) {
                            Ok(result) => {
                                prop_assert!(tree.validate_restored().is_ok());
                                for m in &result.moved {
                                    prop_assert!(
                                        !result.tombstoned.contains(&m.user_id),
                                        "{} is in both moved and tombstoned: {result:?}",
                                        m.user_id
                                    );
                                }
                            }
                            Err(e @ ChangeError::RestoreFailed { .. }) => prop_assert!(false, "{e}"),
                            Err(e @ ChangeError::FinalStateRefused { .. })
                                if !matches!(&e, ChangeError::FinalStateRefused { check: FinalCheck::Orphan, .. }) =>
                            {
                                prop_assert!(false, "{e}")
                            }
                            Err(_) => prop_assert_eq!(snapshot(&tree), before),
                        }
                    }

                    #[test]
                    fn check_change_gives_the_same_answer_as_apply_change((n, steps) in change_set(W, SLOTS)) {
                        let mut a = built_tree(n);
                        let mut b = built_tree(n);
                        prop_assert_eq!(a.check_change(&steps), b.apply_change(&steps).map(|_| ()));
                    }

                    #[test]
                    fn two_fresh_trees_give_the_same_result((n, steps) in change_set(W, SLOTS)) {
                        let mut a = built_tree(n);
                        let mut b = built_tree(n);
                        prop_assert_eq!(a.apply_change(&steps), b.apply_change(&steps));
                        prop_assert_eq!(snapshot(&a), snapshot(&b));
                    }
                }

                #[test]
                fn at_least_one_change_set_in_ten_is_accepted() {
                    let mut runner = TestRunner::deterministic();
                    let strategy = change_set(W, SLOTS);
                    let total = 1000;
                    let mut accepted = 0;
                    let mut by_kind = std::collections::BTreeMap::new();
                    let mut refusals = std::collections::BTreeMap::new();
                    let mut accepted_same_set = 0;
                    let mut refused_same_set = 0;
                    for _ in 0..total {
                        let (n, steps) = strategy.new_tree(&mut runner).unwrap().current();
                        let reach = acts_on_same_set_user(&steps);
                        match built_tree(n).apply_change(&steps) {
                            Ok(_) => {
                                accepted += 1;
                                if reach.contains(&true) {
                                    accepted_same_set += 1;
                                }
                                for step in &steps {
                                    *by_kind.entry(step.kind().to_string()).or_insert(0) += 1;
                                }
                            }
                            Err(e) => {
                                let reached = match &e {
                                    ChangeError::StepRefused { index, .. } => *index,
                                    _ => steps.len(),
                                };
                                if reach[..reached].contains(&true) {
                                    refused_same_set += 1;
                                }
                                *refusals.entry(label(&e)).or_insert(0) += 1
                            }
                        }
                    }
                    println!("{}: {accepted} of {total} change sets accepted; accepted steps by kind {by_kind:?}; refusals {refusals:?}; {accepted_same_set} accepted and {refused_same_set} refused sets act on a user placed earlier in the set", stringify!($name));
                    assert!(accepted * 10 >= total, "{accepted} of {total} change sets accepted");
                    assert!(
                        accepted_same_set * 10 >= accepted,
                        "{accepted_same_set} of {accepted} accepted change sets act on a user placed earlier in the set"
                    );
                    let type_refuses = if SLOTS { SLOTTED_TREES_REFUSE } else { UNILEVEL_REFUSES };
                    for expected in EVERY_TREE_REFUSES.iter().chain(type_refuses) {
                        assert!(refusals.contains_key(*expected), "no {expected} refusal in {total} change sets: {refusals:?}");
                    }
                }
            }
        };
    }

    change_set_properties!(
        unilevel_change_sets,
        UnilevelTree,
        UnilevelTree::new(),
        3,
        false
    );
    change_set_properties!(binary_change_sets, BinaryTree, BinaryTree::new(), 2, true);
    change_set_properties!(
        matrix_change_sets,
        MatrixTree,
        MatrixTree::new(3).unwrap(),
        3,
        true
    );
}
