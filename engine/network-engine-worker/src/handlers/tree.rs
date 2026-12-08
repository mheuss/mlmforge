use std::collections::HashMap;

use network_engine::config::matrix::SpilloverDirection;
use network_engine::tree::binary::BinaryTree;
use network_engine::tree::error::TreeError;
use network_engine::tree::matrix::MatrixTree;
use network_engine::tree::node::Responsored;
use network_engine::tree::unilevel::UnilevelTree;
use uuid::Uuid;

use super::common::{
    NodeResponse, extract_structure_name, get_tree, get_tree_mut, parse_params, parse_pruning_mode,
    parse_u32_param, parse_uuid, tree_error_to_response, tree_exists_message, tree_type_name,
};
use crate::protocol::{Request, Response};
use crate::state::{TreeInstance, WorkerState};

/// One holding-tank entry on the wire.
#[derive(serde::Serialize)]
struct HoldingTankItem {
    user_id: String,
    sponsor_user_id: Option<String>,
    enrolled_at: i64,
}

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
            match MatrixTree::new(width, spillover) {
                Ok(t) => TreeInstance::Matrix(t),
                Err(e) => return tree_error_to_response(&request.id, e),
            }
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

// --- Mutation effects ---

/// Whether a mutation handler applies its mutation or only runs its checks.
#[derive(Clone, Copy)]
enum Effect {
    Apply,
    Check,
}

/// The response to an add that ran.
fn added_response<T>(request_id: &str, outcome: Result<T, TreeError>) -> Response {
    match outcome {
        Ok(_) => Response::success(request_id.to_string(), serde_json::json!({"added": true})),
        Err(e) => tree_error_to_response(request_id, e),
    }
}

/// The response to a removal that reports only the responsored moves.
fn removed_response(request_id: &str, outcome: Result<Vec<Responsored>, TreeError>) -> Response {
    match outcome {
        Ok(responsored) => Response::success(
            request_id.to_string(),
            serde_json::json!({
                "removed": true,
                "responsored": responsored_json(&responsored),
            }),
        ),
        Err(e) => tree_error_to_response(request_id, e),
    }
}

/// The response to a check that ran under `check_mutation`.
fn checked_response(request_id: &str, outcome: Result<(), TreeError>) -> Response {
    match outcome {
        Ok(()) => Response::success(request_id.to_string(), serde_json::json!({"checked": true})),
        Err(e) => tree_error_to_response(request_id, e),
    }
}

/// The refusal for a mutation `check_mutation` has no check for.
fn uncheckable(request_id: &str, what: &str) -> Response {
    Response::error(
        request_id.to_string(),
        "UNSUPPORTED_OP",
        format!("check_mutation does not cover {}", what),
    )
}

pub(crate) fn handle_check_mutation(state: &mut WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let mutation = match params.get("mutation").and_then(|v| v.as_str()) {
        Some(m) => m,
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing mutation (add_root, add_node, add_node_at, or remove_node)",
            );
        }
    };
    match mutation {
        "add_root" => add_root(state, request, Effect::Check),
        "add_node" => add_node(state, request, Effect::Check),
        "add_node_at" => add_node_at(state, request, Effect::Check),
        "remove_node" => remove_node(state, request, Effect::Check),
        other => Response::error(
            request.id.clone(),
            "INVALID_PARAMS",
            format!("unknown mutation: {}", other),
        ),
    }
}

// --- Tree mutation handlers ---

pub(crate) fn handle_add_root(state: &mut WorkerState, request: &Request) -> Response {
    add_root(state, request, Effect::Apply)
}

fn add_root(state: &mut WorkerState, request: &Request, effect: Effect) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match extract_structure_name(&params, &request.id) {
        Ok(s) => s,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let enrolled_at = match params.get("enrolled_at").and_then(|v| v.as_i64()) {
        Some(ts) => ts,
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing or invalid enrolled_at (must be integer)",
            );
        }
    };

    let tree = match get_tree_mut(state, &structure, &request.id) {
        Ok(t) => t,
        Err(resp) => return resp,
    };

    if let (
        TreeInstance::Unilevel(_) | TreeInstance::Binary(_) | TreeInstance::Matrix(_),
        Some(position),
    ) = (&*tree, params.get("position"))
    {
        return Response::error(
            request.id.clone(),
            "INVALID_PARAMS",
            format!("add_root carries position {position}; add_root takes no position"),
        );
    }

    let rid = request.id.as_str();
    match (tree, effect) {
        (TreeInstance::Unilevel(t), Effect::Apply) => {
            added_response(rid, t.add_root(user_id, enrolled_at))
        }
        (TreeInstance::Unilevel(t), Effect::Check) => {
            checked_response(rid, t.check_add_root(user_id))
        }
        (TreeInstance::Binary(t), Effect::Apply) => {
            added_response(rid, t.add_root(user_id, enrolled_at))
        }
        (TreeInstance::Binary(t), Effect::Check) => {
            checked_response(rid, t.check_add_root(user_id))
        }
        (TreeInstance::Matrix(t), Effect::Apply) => {
            added_response(rid, t.add_root(user_id, enrolled_at))
        }
        (TreeInstance::Matrix(t), Effect::Check) => {
            checked_response(rid, t.check_add_root(user_id))
        }
        (TreeInstance::BoardPlan(_) | TreeInstance::Streamline(_), _) => Response::error(
            request.id.clone(),
            "UNSUPPORTED_OP",
            "add_root is not supported for this structure type",
        ),
    }
}

pub(crate) fn handle_add_node(state: &mut WorkerState, request: &Request) -> Response {
    add_node(state, request, Effect::Apply)
}

fn add_node(state: &mut WorkerState, request: &Request, effect: Effect) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match extract_structure_name(&params, &request.id) {
        Ok(s) => s,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let sponsor_id = match parse_uuid(&params, "sponsor_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let enrolled_at = match params.get("enrolled_at").and_then(|v| v.as_i64()) {
        Some(ts) => ts,
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing or invalid enrolled_at (must be integer)",
            );
        }
    };

    let tree = match get_tree_mut(state, &structure, &request.id) {
        Ok(t) => t,
        Err(resp) => return resp,
    };

    let rid = request.id.as_str();
    match tree {
        TreeInstance::Unilevel(t) => {
            let parent_id = match parse_uuid(&params, "parent_id", &request.id) {
                Ok(id) => id,
                Err(resp) => return resp,
            };
            if let Some(position) = params.get("position") {
                return Response::error(
                    request.id.clone(),
                    "INVALID_PARAMS",
                    format!(
                        "unilevel add_node carries position {position}; unilevel trees have no slots"
                    ),
                );
            }
            match effect {
                Effect::Apply => {
                    added_response(rid, t.add_node(user_id, parent_id, sponsor_id, enrolled_at))
                }
                Effect::Check => {
                    checked_response(rid, t.check_add_node(user_id, parent_id, sponsor_id))
                }
            }
        }
        TreeInstance::Binary(t) => {
            let parent_id = match parse_uuid(&params, "parent_id", &request.id) {
                Ok(id) => id,
                Err(resp) => return resp,
            };
            let position = match params.get("position").and_then(|v| v.as_u64()) {
                Some(p) => match usize::try_from(p) {
                    Ok(pos) => pos,
                    Err(_) => {
                        return Response::error(
                            request.id.clone(),
                            "INVALID_PARAMS",
                            format!("position {} exceeds platform limit", p),
                        );
                    }
                },
                None => {
                    return Response::error(
                        request.id.clone(),
                        "MISSING_PARAM",
                        "missing position (required for binary)",
                    );
                }
            };
            match effect {
                Effect::Apply => added_response(
                    rid,
                    t.add_node(user_id, parent_id, position, sponsor_id, enrolled_at),
                ),
                Effect::Check => checked_response(
                    rid,
                    t.check_add_node(user_id, parent_id, position, sponsor_id),
                ),
            }
        }
        TreeInstance::Matrix(t) => match effect {
            Effect::Apply => added_response(rid, t.add_node(user_id, sponsor_id, enrolled_at)),
            Effect::Check => uncheckable(rid, "add_node on matrix trees"),
        },
        TreeInstance::BoardPlan(_) | TreeInstance::Streamline(_) => Response::error(
            request.id.clone(),
            "UNSUPPORTED_OP",
            "add_node is not supported for this structure type",
        ),
    }
}

pub(crate) fn handle_add_node_at(state: &mut WorkerState, request: &Request) -> Response {
    add_node_at(state, request, Effect::Apply)
}

fn add_node_at(state: &mut WorkerState, request: &Request, effect: Effect) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match extract_structure_name(&params, &request.id) {
        Ok(s) => s,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let sponsor_id = match parse_uuid(&params, "sponsor_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let parent_id = match parse_uuid(&params, "parent_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let position = match params.get("position").and_then(|v| v.as_u64()) {
        Some(p) => match u8::try_from(p) {
            Ok(pos) => pos,
            Err(_) => {
                return Response::error(
                    request.id.clone(),
                    "INVALID_PARAMS",
                    format!("position {} exceeds u8 limit", p),
                );
            }
        },
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing position (required for add_node_at)",
            );
        }
    };
    let enrolled_at = match params.get("enrolled_at").and_then(|v| v.as_i64()) {
        Some(ts) => ts,
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing or invalid enrolled_at (must be integer)",
            );
        }
    };

    let tree = match get_tree_mut(state, &structure, &request.id) {
        Ok(t) => t,
        Err(resp) => return resp,
    };

    let rid = request.id.as_str();
    match (tree, effect) {
        (TreeInstance::Matrix(t), Effect::Apply) => added_response(
            rid,
            t.add_node_at(user_id, sponsor_id, parent_id, position, enrolled_at),
        ),
        (TreeInstance::Matrix(t), Effect::Check) => checked_response(
            rid,
            t.check_add_node_at(user_id, sponsor_id, parent_id, position),
        ),
        _ => Response::error(
            request.id.clone(),
            "INVALID_PARAMS",
            "add_node_at is only supported for matrix trees",
        ),
    }
}

/// Builds the wire JSON for a list of responsored moves.
fn responsored_json(moved: &[Responsored]) -> Vec<serde_json::Value> {
    moved
        .iter()
        .map(|r| {
            serde_json::json!({
                "user_id": r.user_id.to_string(),
                "new_sponsor_id": r.new_sponsor_id.to_string(),
            })
        })
        .collect()
}

pub(crate) fn handle_remove_node(state: &mut WorkerState, request: &Request) -> Response {
    remove_node(state, request, Effect::Apply)
}

fn remove_node(state: &mut WorkerState, request: &Request, effect: Effect) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match extract_structure_name(&params, &request.id) {
        Ok(s) => s,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };

    let tree = match get_tree_mut(state, &structure, &request.id) {
        Ok(t) => t,
        Err(resp) => return resp,
    };

    let rid = request.id.as_str();
    match tree {
        TreeInstance::Unilevel(t) => match effect {
            Effect::Apply => removed_response(rid, t.remove_node(user_id)),
            Effect::Check => checked_response(rid, t.check_remove_node(user_id)),
        },
        TreeInstance::Binary(t) => match effect {
            Effect::Apply => removed_response(rid, t.remove_node(user_id)),
            Effect::Check => checked_response(rid, t.check_remove_node(user_id)),
        },
        TreeInstance::Matrix(t) => {
            let mode = match parse_pruning_mode(&params, &request.id) {
                Ok(m) => m,
                Err(resp) => return resp,
            };
            // After the pruning-mode parse, so a check without one answers
            // MISSING_PARAM as remove_node does.
            match effect {
                Effect::Check => return checked_response(rid, t.check_remove_node(user_id, mode)),
                Effect::Apply => {}
            }
            match t.remove_node(user_id, mode) {
                Ok(result) => {
                    let promoted = result.promoted.map(|u| u.to_string());
                    let repositioned: Vec<String> =
                        result.repositioned.iter().map(|u| u.to_string()).collect();
                    let moved_to_tank: Vec<String> =
                        result.moved_to_tank.iter().map(|u| u.to_string()).collect();
                    let relocated: Vec<serde_json::Value> = result
                        .relocated
                        .iter()
                        .map(|r| {
                            serde_json::json!({
                                "user_id": r.user_id.to_string(),
                                "parent_id": r.parent_id.to_string(),
                                "position": r.position,
                                "depth": r.depth,
                            })
                        })
                        .collect();
                    Response::success(
                        request.id.clone(),
                        serde_json::json!({
                            "removed": result.removed.to_string(),
                            "promoted": promoted,
                            "repositioned": repositioned,
                            "moved_to_tank": moved_to_tank,
                            "relocated": relocated,
                            "responsored": responsored_json(&result.responsored),
                        }),
                    )
                }
                Err(e) => tree_error_to_response(&request.id, e),
            }
        }
        TreeInstance::BoardPlan(_) | TreeInstance::Streamline(_) => Response::error(
            request.id.clone(),
            "UNSUPPORTED_OP",
            "remove_node is not supported for this structure type",
        ),
    }
}

// --- Holding tank handlers (matrix-only) ---

pub(crate) fn handle_get_holding_tank(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };

    let tree = match get_tree(state, &params, &request.id) {
        Ok(t) => t,
        Err(resp) => return resp,
    };

    match tree {
        TreeInstance::Matrix(t) => {
            let sponsor_id = match params.get("sponsor_id") {
                Some(v) => {
                    let s = match v.as_str() {
                        Some(s) => s,
                        None => {
                            return Response::error(
                                request.id.clone(),
                                "INVALID_UUID",
                                "invalid sponsor_id",
                            );
                        }
                    };
                    match Uuid::parse_str(s) {
                        Ok(id) => Some(id),
                        Err(_) => {
                            return Response::error(
                                request.id.clone(),
                                "INVALID_UUID",
                                format!("invalid sponsor_id: {}", s),
                            );
                        }
                    }
                }
                None => None,
            };

            let entries = t.get_holding_tank(sponsor_id);
            let items: Vec<HoldingTankItem> = entries
                .iter()
                .map(|e| HoldingTankItem {
                    user_id: e.user_id.to_string(),
                    sponsor_user_id: e.sponsor_user_id.map(|id| id.to_string()),
                    enrolled_at: e.enrolled_at,
                })
                .collect();

            Response::success(request.id.clone(), &items)
        }
        _ => Response::error(
            request.id.clone(),
            "INVALID_PARAMS",
            "get_holding_tank is only supported for matrix trees",
        ),
    }
}

pub(crate) fn handle_place_from_tank(state: &mut WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match extract_structure_name(&params, &request.id) {
        Ok(s) => s,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let parent_id = match parse_uuid(&params, "parent_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let position = match params.get("position").and_then(|v| v.as_u64()) {
        Some(p) => match u8::try_from(p) {
            Ok(pos) => pos,
            Err(_) => {
                return Response::error(
                    request.id.clone(),
                    "INVALID_PARAMS",
                    format!("position {} exceeds u8 limit", p),
                );
            }
        },
        None => {
            return Response::error(request.id.clone(), "MISSING_PARAM", "missing position");
        }
    };

    let tree = match get_tree_mut(state, &structure, &request.id) {
        Ok(t) => t,
        Err(resp) => return resp,
    };

    match tree {
        TreeInstance::Matrix(t) => match t.place_from_tank(user_id, parent_id, position) {
            Ok(_) => Response::success(request.id.clone(), serde_json::json!({"placed": true})),
            Err(e) => tree_error_to_response(&request.id, e),
        },
        _ => Response::error(
            request.id.clone(),
            "INVALID_PARAMS",
            "place_from_tank is only supported for matrix trees",
        ),
    }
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
