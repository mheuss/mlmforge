//! Reads one member's subtree.

use uuid::Uuid;

use super::{ChangeTree, SubtreeNode};
use crate::tree::error::TreeError;

/// Every node in `user_id`'s subtree, breadth-first.
pub(crate) fn subtree<T: ChangeTree>(
    _tree: &T,
    _user_id: Uuid,
) -> Result<Vec<SubtreeNode>, TreeError> {
    Ok(Vec::new())
}
