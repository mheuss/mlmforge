//! Ordered tree changes applied whole or not at all.
#![allow(dead_code)]

pub(crate) mod checks;
#[cfg(any(test, feature = "fault-injection"))]
pub mod fault;
#[cfg(not(any(test, feature = "fault-injection")))]
mod fault;
pub(crate) mod journal;
pub(crate) mod steps;
mod subtree;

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
    /// Refuses a user this tree cannot place.
    fn check_new_user(&self, _user_id: Uuid) -> Result<(), TreeError> {
        Ok(())
    }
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

/// The kind of a step, for messages and results.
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
    #[error("cannot detach the root {0} with this step")]
    RootCannotDetach(Uuid),
    #[error("cannot detach the root {user_id} while other live nodes remain ({others})")]
    RootDetachLeavesNodes { user_id: Uuid, others: usize },
    #[error("the root {0} cannot take a sponsor")]
    RootCannotTakeSponsor(Uuid),
    #[error("user {0} cannot sponsor itself")]
    SponsorIsSelf(Uuid),
    #[error("sponsoring {user_id} by {sponsor_id} would make a sponsor cycle")]
    SponsorCycle { user_id: Uuid, sponsor_id: Uuid },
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
            StepRefusal::RootDetachLeavesNodes { .. } => Some("ROOT_DETACH_LEAVES_NODES"),
            StepRefusal::RootCannotTakeSponsor(_) => Some("ROOT_CANNOT_TAKE_SPONSOR"),
            StepRefusal::SponsorIsSelf(_) => Some("SPONSOR_IS_SELF"),
            StepRefusal::SponsorCycle { .. } => Some("SPONSOR_CYCLE_WOULD_FORM"),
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
    #[error("restoring the tree failed{}: {detail}", failed_step.map(|(i, k)| format!(" after step {i} ({k})")).unwrap_or_default())]
    RestoreFailed {
        failed_step: Option<(usize, StepKind)>,
        detail: String,
    },
}

/// A live node whose parent, slot or depth a change set changed.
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

/// What an applied change set did, for the projection.
#[derive(Debug, Clone, PartialEq, Default, Serialize)]
pub struct ApplyResult {
    pub tombstoned: Vec<Uuid>,
    pub moved: Vec<MovedNode>,
    pub detached_subtrees: Vec<DetachedSubtree>,
}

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
            StepRefusal::RootDetachLeavesNodes {
                user_id: u,
                others: 1,
            },
            StepRefusal::RootCannotTakeSponsor(u),
            StepRefusal::SponsorIsSelf(u),
            StepRefusal::SponsorCycle {
                user_id: u,
                sponsor_id: u,
            },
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
                "ROOT_DETACH_LEAVES_NODES",
                "ROOT_CANNOT_TAKE_SPONSOR",
                "SPONSOR_IS_SELF",
                "SPONSOR_CYCLE_WOULD_FORM",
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
}
