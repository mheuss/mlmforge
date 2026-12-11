use std::collections::HashMap;

use network_engine::config::matrix::SpilloverDirection;
use network_engine::tree::binary::BinaryTree;
use network_engine::tree::error::TreeError;
use network_engine::tree::matrix::MatrixTree;
use network_engine::tree::unilevel::UnilevelTree;

use super::common::{
    NodeResponse, extract_structure_name, get_tree, parse_params, parse_u32_param, parse_uuid,
    tree_error_to_response, tree_exists_message, tree_type_name,
};
use crate::protocol::{Request, Response};
use crate::state::{TreeInstance, WorkerState};

// --- Tree lifecycle handler ---

pub(crate) fn handle_create_tree(state: &mut WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match extract_structure_name(&params, &request.id) {
        Ok(s) => s,
        Err(resp) => return resp,
    };
    let tree_type = match params.get("tree_type").and_then(|v| v.as_str()) {
        Some(t) => t,
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing tree_type (unilevel, binary, or matrix)",
            );
        }
    };

    if state.trees.contains_key(&structure) || state.unusable.contains_key(&structure) {
        return Response::error(
            request.id.clone(),
            "TREE_EXISTS",
            tree_exists_message(
                state,
                &structure,
                format!("tree '{}' already exists", structure),
            ),
        );
    }

    let instance = match tree_type {
        "unilevel" => TreeInstance::Unilevel(UnilevelTree::new()),
        "binary" => TreeInstance::Binary(BinaryTree::new()),
        "matrix" => {
            let width = match params
                .get("width")
                .and_then(|v| v.as_u64())
                .and_then(|v| u8::try_from(v).ok())
            {
                Some(w) => w,
                None => {
                    return Response::error(
                        request.id.clone(),
                        "MISSING_PARAM",
                        "missing or invalid width (must be integer >= 2)",
                    );
                }
            };
            let spillover_str = match params.get("spillover") {
                Some(v) => match v.as_str() {
                    Some(s) => s,
                    None => {
                        return Response::error(
                            request.id.clone(),
                            "INVALID_PARAMS",
                            "spillover must be a string",
                        );
                    }
                },
                None => {
                    return Response::error(
                        request.id.clone(),
                        "MISSING_PARAM",
                        "missing spillover",
                    );
                }
            };
            let spillover = match spillover_str {
                "breadth_first" => SpilloverDirection::BreadthFirst,
                "depth_first" => SpilloverDirection::DepthFirst,
                other => {
                    return Response::error(
                        request.id.clone(),
                        "INVALID_PARAMS",
                        format!("unsupported spillover: {}", other),
                    );
                }
            };
            let tree = match MatrixTree::new(width) {
                Ok(t) => t,
                Err(e) => return tree_error_to_response(&request.id, e),
            };
            if matches!(spillover, SpilloverDirection::DepthFirst) {
                return tree_error_to_response(&request.id, TreeError::UnsupportedSpillover);
            }
            TreeInstance::Matrix(tree)
        }
        _ => {
            return Response::error(
                request.id.clone(),
                "INVALID_PARAMS",
                format!("unknown tree_type: {}", tree_type),
            );
        }
    };

    state.trees.insert(structure, instance);
    Response::success(request.id.clone(), serde_json::json!({"created": true}))
}

/// Removes a named structure of any kind and reports whether it existed.
///
/// Params: structure.
pub(crate) fn handle_drop_structure(state: &mut WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match extract_structure_name(&params, &request.id) {
        Ok(s) => s,
        Err(resp) => return resp,
    };
    let dropped_tree = state.trees.remove(&structure).is_some();
    let dropped_unusable = state.unusable.remove(&structure).is_some();
    let dropped = dropped_tree || dropped_unusable;
    Response::success(
        request.id.clone(),
        serde_json::json!({ "dropped": dropped }),
    )
}

// --- Tree query handlers ---

pub(crate) fn handle_get_parent(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };

    let tree = match get_tree(state, &params, &request.id) {
        Ok(t) => t,
        Err(resp) => return resp,
    };

    let nav = match tree.as_navigator() {
        Some(n) => n,
        None => {
            return Response::error(
                request.id.clone(),
                "UNSUPPORTED_OP",
                format!(
                    "operation not supported for {} structures",
                    tree_type_name(tree)
                ),
            );
        }
    };

    match nav.get_parent(user_id) {
        Ok(Some(node)) => Response::success(request.id.clone(), NodeResponse::from_node(node)),
        Ok(None) => Response::success(request.id.clone(), serde_json::Value::Null),
        Err(e) => tree_error_to_response(&request.id, e),
    }
}

pub(crate) fn handle_get_children(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };

    let tree = match get_tree(state, &params, &request.id) {
        Ok(t) => t,
        Err(resp) => return resp,
    };

    let nav = match tree.as_navigator() {
        Some(n) => n,
        None => {
            return Response::error(
                request.id.clone(),
                "UNSUPPORTED_OP",
                format!(
                    "operation not supported for {} structures",
                    tree_type_name(tree)
                ),
            );
        }
    };

    match nav.get_children(user_id) {
        Ok(nodes) => {
            let items: Vec<NodeResponse> =
                nodes.iter().map(|n| NodeResponse::from_node(n)).collect();
            Response::success(request.id.clone(), &items)
        }
        Err(e) => tree_error_to_response(&request.id, e),
    }
}

pub(crate) fn handle_get_upline(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let depth = match parse_u32_param(&params, "depth", &request.id) {
        Ok(d) => d.unwrap_or(0),
        Err(resp) => return resp,
    };

    let tree = match get_tree(state, &params, &request.id) {
        Ok(t) => t,
        Err(resp) => return resp,
    };

    let nav = match tree.as_navigator() {
        Some(n) => n,
        None => {
            return Response::error(
                request.id.clone(),
                "UNSUPPORTED_OP",
                format!(
                    "operation not supported for {} structures",
                    tree_type_name(tree)
                ),
            );
        }
    };

    match nav.get_upline(user_id, depth) {
        Ok(nodes) => {
            let items: Vec<NodeResponse> =
                nodes.iter().map(|n| NodeResponse::from_node(n)).collect();
            Response::success(request.id.clone(), &items)
        }
        Err(e) => tree_error_to_response(&request.id, e),
    }
}

pub(crate) fn handle_get_downline(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let depth = match parse_u32_param(&params, "depth", &request.id) {
        Ok(d) => d.unwrap_or(0),
        Err(resp) => return resp,
    };

    let tree = match get_tree(state, &params, &request.id) {
        Ok(t) => t,
        Err(resp) => return resp,
    };

    let nav = match tree.as_navigator() {
        Some(n) => n,
        None => {
            return Response::error(
                request.id.clone(),
                "UNSUPPORTED_OP",
                format!(
                    "operation not supported for {} structures",
                    tree_type_name(tree)
                ),
            );
        }
    };

    match nav.get_downline(user_id, depth) {
        Ok(nodes) => {
            let items: Vec<NodeResponse> =
                nodes.iter().map(|n| NodeResponse::from_node(n)).collect();
            Response::success(request.id.clone(), &items)
        }
        Err(e) => tree_error_to_response(&request.id, e),
    }
}

pub(crate) fn handle_get_position(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };

    let tree = match get_tree(state, &params, &request.id) {
        Ok(t) => t,
        Err(resp) => return resp,
    };

    let nav = match tree.as_navigator() {
        Some(n) => n,
        None => {
            return Response::error(
                request.id.clone(),
                "UNSUPPORTED_OP",
                format!(
                    "operation not supported for {} structures",
                    tree_type_name(tree)
                ),
            );
        }
    };

    match nav.get_position(user_id) {
        Ok(pos) => {
            // Convert downline_counts from HashMap<usize, usize> to a JSON object
            // with string keys (JSON requires string keys).
            let downline_counts: HashMap<String, usize> = pos
                .downline_counts
                .iter()
                .map(|(k, v)| (k.to_string(), *v))
                .collect();

            let parent_user_id = pos.parent_user_id.map(|id| id.to_string());
            let sponsor_user_id = pos.sponsor_user_id.map(|id| id.to_string());

            Response::success(
                request.id.clone(),
                serde_json::json!({
                    "user_id": pos.user_id.to_string(),
                    "parent_user_id": parent_user_id,
                    "sponsor_user_id": sponsor_user_id,
                    "position": pos.position,
                    "depth": pos.depth,
                    "child_count": pos.child_count,
                    "downline_counts": downline_counts,
                    "enrolled_at": pos.enrolled_at,
                }),
            )
        }
        Err(e) => tree_error_to_response(&request.id, e),
    }
}

pub(crate) fn handle_is_descendant_of(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let ancestor_id = match parse_uuid(&params, "ancestor_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };

    let tree = match get_tree(state, &params, &request.id) {
        Ok(t) => t,
        Err(resp) => return resp,
    };

    let nav = match tree.as_navigator() {
        Some(n) => n,
        None => {
            return Response::error(
                request.id.clone(),
                "UNSUPPORTED_OP",
                format!(
                    "operation not supported for {} structures",
                    tree_type_name(tree)
                ),
            );
        }
    };

    match nav.is_descendant_of(user_id, ancestor_id) {
        Ok(is_desc) => Response::success(
            request.id.clone(),
            serde_json::json!({"is_descendant": is_desc}),
        ),
        Err(e) => tree_error_to_response(&request.id, e),
    }
}

// --- Sponsor query handlers ---

pub(crate) fn handle_get_sponsor(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };

    let tree = match get_tree(state, &params, &request.id) {
        Ok(t) => t,
        Err(resp) => return resp,
    };

    let nav = match tree.as_navigator() {
        Some(n) => n,
        None => {
            return Response::error(
                request.id.clone(),
                "UNSUPPORTED_OP",
                format!(
                    "operation not supported for {} structures",
                    tree_type_name(tree)
                ),
            );
        }
    };

    match nav.get_sponsor(user_id) {
        Ok(Some(node)) => Response::success(request.id.clone(), NodeResponse::from_node(node)),
        Ok(None) => Response::success(request.id.clone(), serde_json::Value::Null),
        Err(e) => tree_error_to_response(&request.id, e),
    }
}

pub(crate) fn handle_get_sponsor_upline(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let depth = match parse_u32_param(&params, "depth", &request.id) {
        Ok(d) => d.unwrap_or(0),
        Err(resp) => return resp,
    };

    let tree = match get_tree(state, &params, &request.id) {
        Ok(t) => t,
        Err(resp) => return resp,
    };

    let nav = match tree.as_navigator() {
        Some(n) => n,
        None => {
            return Response::error(
                request.id.clone(),
                "UNSUPPORTED_OP",
                format!(
                    "operation not supported for {} structures",
                    tree_type_name(tree)
                ),
            );
        }
    };

    match nav.get_sponsor_upline(user_id, depth) {
        Ok(nodes) => {
            let items: Vec<NodeResponse> =
                nodes.iter().map(|n| NodeResponse::from_node(n)).collect();
            Response::success(request.id.clone(), &items)
        }
        Err(e) => tree_error_to_response(&request.id, e),
    }
}

pub(crate) fn handle_get_sponsored(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };

    let tree = match get_tree(state, &params, &request.id) {
        Ok(t) => t,
        Err(resp) => return resp,
    };

    let nav = match tree.as_navigator() {
        Some(n) => n,
        None => {
            return Response::error(
                request.id.clone(),
                "UNSUPPORTED_OP",
                format!(
                    "operation not supported for {} structures",
                    tree_type_name(tree)
                ),
            );
        }
    };

    match nav.get_sponsored(user_id) {
        Ok(nodes) => {
            let items: Vec<NodeResponse> =
                nodes.iter().map(|n| NodeResponse::from_node(n)).collect();
            Response::success(request.id.clone(), &items)
        }
        Err(e) => tree_error_to_response(&request.id, e),
    }
}
