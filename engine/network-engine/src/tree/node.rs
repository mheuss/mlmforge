use serde::{Deserialize, Serialize};
use uuid::Uuid;

/// Index into the arena's node Vec.
///
/// Lightweight handle (one `usize`). Not a pointer.
/// Only meaningful within the tree that created it.
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
pub struct NodeIndex(pub(crate) usize);

/// A recruit whose sponsor a removal moved, and who it moved them to.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub struct Responsored {
    pub user_id: Uuid,
    pub new_sponsor_id: Uuid,
}

/// A node in the tree arena.
///
/// Stores two sets of relationships as arena indices:
/// - Placement topology: `parent` / `children` — who is above/below in the tree.
/// - Sponsor topology: `sponsor` / `sponsored` — who recruited whom.
///
/// Both edge types use arena indices for cache-friendly traversal.
/// The tree stores sponsor edges as data for traversal but does not
/// use them to make placement decisions (decision 020).
///
/// Public fields (`user_id`, `depth`, `enrolled_at`) are the read-only
/// surface for consumers who receive `&Node` from traversal methods.
/// Structural fields are crate-internal because they hold arena indices
/// that are meaningless outside the tree.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Node {
    pub user_id: Uuid,
    pub(crate) parent: Option<NodeIndex>,
    pub(crate) children: Vec<NodeIndex>,
    pub(crate) sponsor: Option<NodeIndex>,
    pub(crate) sponsored: Vec<NodeIndex>,
    pub depth: u32,
    /// Unix timestamp in seconds when the user was enrolled.
    pub enrolled_at: i64,
}
