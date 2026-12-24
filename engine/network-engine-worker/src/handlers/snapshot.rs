use network_engine::board_plan::{BoardPlanEngine, BoardSet};
use network_engine::streamline::StreamlineEngine;
use network_engine::tree::binary::BinaryTree;
use network_engine::tree::matrix::MatrixTree;
use network_engine::tree::unilevel::UnilevelTree;

use super::common::{parse_params, parse_params_as, refuse_unusable, tree_exists_message};
use crate::protocol::{Request, Response};
use crate::state::{TreeInstance, WorkerState};

/// The snapshot format this worker writes and restores.
const SNAPSHOT_FORMAT: u32 = 2;

/// A snapshot payload: the tree's own JSON under its format and a tag naming
/// its type.
///
/// `data` is already serialized, so the tree does not become a
/// `serde_json::Value` on the way out. That also rules out `json!`, which can
/// only nest a `Value`.
#[derive(serde::Serialize)]
struct Snapshot<'a> {
    format: u32,
    tree_type: &'a str,
    data: Box<serde_json::value::RawValue>,
}

/// Serializes a tree or board plan engine for snapshot persistence.
///
/// Params: structure.
///
/// Do not replace the `SERIALIZATION_ERROR` arm with an `expect`.
pub(crate) fn handle_take_snapshot(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match params.get("structure").and_then(|v| v.as_str()) {
        Some(s) => s,
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing structure name",
            );
        }
    };

    if let Err(resp) = refuse_unusable(state, structure, &request.id) {
        return resp;
    }
    let tree = match state.trees.get(structure) {
        Some(t) => t,
        None => {
            return Response::error(
                request.id.clone(),
                "STRUCTURE_NOT_FOUND",
                format!("structure '{}' not found", structure),
            );
        }
    };

    let snapshot = match tree {
        TreeInstance::Unilevel(t) => serde_json::value::to_raw_value(t),
        TreeInstance::Binary(t) => serde_json::value::to_raw_value(t),
        TreeInstance::Matrix(t) => serde_json::value::to_raw_value(t),
        TreeInstance::BoardPlan(e) => serde_json::value::to_raw_value(e),
        TreeInstance::BoardSet(e) => serde_json::value::to_raw_value(e),
        TreeInstance::Streamline(e) => serde_json::value::to_raw_value(e),
    };

    match snapshot {
        Ok(data) => {
            let tree_type = match tree {
                TreeInstance::Unilevel(_) => "unilevel",
                TreeInstance::Binary(_) => "binary",
                TreeInstance::Matrix(_) => "matrix",
                TreeInstance::BoardPlan(_) | TreeInstance::BoardSet(_) => "board_plan",
                TreeInstance::Streamline(_) => "streamline",
            };
            Response::success(
                request.id.clone(),
                Snapshot {
                    format: SNAPSHOT_FORMAT,
                    tree_type,
                    data,
                },
            )
        }
        Err(e) => Response::error(
            request.id.clone(),
            "SERIALIZATION_ERROR",
            format!("failed to serialize snapshot: {}", e),
        ),
    }
}

/// Appended to a snapshot parse failure so the reported position is not read as
/// an offset into the request line.
const POSITION_NOTE: &str = "(the position counts into the snapshot payload, not the request line)";

/// Top-level fields of a unilevel snapshot's data.
const UNILEVEL_FIELDS: &[&str] = &["arena"];

/// Top-level fields of a binary snapshot's data.
const BINARY_FIELDS: &[&str] = &["arena", "slots"];

/// Top-level fields of a matrix snapshot's data.
const MATRIX_FIELDS: &[&str] = &["arena", "slots", "width"];

/// Returns the top-level fields a `tree_type` snapshot carries, or None outside unilevel, binary and matrix.
fn tree_fields(tree_type: &str) -> Option<&'static [&'static str]> {
    match tree_type {
        "unilevel" => Some(UNILEVEL_FIELDS),
        "binary" => Some(BINARY_FIELDS),
        "matrix" => Some(MATRIX_FIELDS),
        _ => None,
    }
}

/// Returns the top-level fields of `data`, or None when it is not a JSON object.
fn top_level_fields(
    data: &serde_json::value::RawValue,
) -> Option<std::collections::BTreeMap<String, serde::de::IgnoredAny>> {
    serde_json::from_str(data.get()).ok()
}

/// Whether board plan snapshot data holds a structure's settings.
fn holds_board_settings(data: &serde_json::value::RawValue) -> bool {
    top_level_fields(data).is_some_and(|fields| fields.contains_key("config"))
}

/// Names the fields in `data` that another tree type's snapshot carries and a `tree_type` snapshot does not.
fn foreign_tree_fields(tree_type: &str, data: &serde_json::value::RawValue) -> Vec<&'static str> {
    let Some(own) = tree_fields(tree_type) else {
        return Vec::new();
    };
    let Some(keys) = top_level_fields(data) else {
        return Vec::new();
    };
    let mut foreign: Vec<&'static str> = [UNILEVEL_FIELDS, BINARY_FIELDS, MATRIX_FIELDS]
        .concat()
        .into_iter()
        .filter(|field| !own.contains(field) && keys.contains_key(*field))
        .collect();
    foreign.sort_unstable();
    foreign.dedup();
    foreign
}

/// Names a structure type in a restore refusal, or None for an unknown `tree_type`.
fn snapshot_label(tree_type: &str) -> Option<&'static str> {
    match tree_type {
        "unilevel" => Some("unilevel"),
        "binary" => Some("binary"),
        "matrix" => Some("matrix"),
        "board_plan" => Some("board plan"),
        "streamline" => Some("streamline"),
        _ => None,
    }
}

/// Restores a structure from a snapshot under a name not already in use.
///
/// Params: structure, format, tree_type, data.
pub(crate) fn handle_restore_snapshot(state: &mut WorkerState, request: &Request) -> Response {
    #[derive(serde::Deserialize)]
    struct Params {
        structure: String,
        format: u32,
        tree_type: String,
        data: Box<serde_json::value::RawValue>,
    }

    let params: Params = match parse_params_as(&request.params) {
        Ok(p) => p,
        Err(e) => {
            return Response::error(
                request.id.clone(),
                "INVALID_PARAMS",
                format!("{e} (the position counts into the params value)"),
            );
        }
    };

    if state.trees.contains_key(&params.structure) || state.unusable.contains_key(&params.structure)
    {
        return Response::error(
            request.id.clone(),
            "TREE_EXISTS",
            tree_exists_message(
                state,
                &params.structure,
                format!(
                    "structure '{}' already exists; drop it with drop_structure before restoring",
                    params.structure
                ),
            ),
        );
    }

    if params.format != SNAPSHOT_FORMAT {
        return Response::error(
            request.id.clone(),
            "INVALID_PARAMS",
            format!(
                "snapshot format is {}; this worker restores format {SNAPSHOT_FORMAT}",
                params.format
            ),
        );
    }

    if let Some(label) = snapshot_label(&params.tree_type) {
        if params.data.get().trim_start().starts_with('[') {
            return Response::error(
                request.id.clone(),
                "INVALID_PARAMS",
                format!("{label} snapshot data is a JSON array, not an object"),
            );
        }
    }

    let foreign = foreign_tree_fields(&params.tree_type, &params.data);
    if !foreign.is_empty() {
        return Response::error(
            request.id.clone(),
            "INVALID_PARAMS",
            format!(
                "snapshot data carries fields a {} snapshot does not have: {}",
                params.tree_type,
                foreign.join(", ")
            ),
        );
    }

    let instance = match params.tree_type.as_str() {
        "unilevel" => match serde_json::from_str::<UnilevelTree>(params.data.get()) {
            Ok(t) => match t.validate_restored() {
                Ok(()) => TreeInstance::Unilevel(t),
                Err(err) => {
                    return Response::error(
                        request.id.clone(),
                        "INCONSISTENT_SNAPSHOT",
                        err.to_string(),
                    );
                }
            },
            Err(e) => {
                return Response::error(
                    request.id.clone(),
                    "INVALID_PARAMS",
                    format!("failed to deserialize unilevel snapshot: {e} {POSITION_NOTE}"),
                );
            }
        },
        "binary" => match serde_json::from_str::<BinaryTree>(params.data.get()) {
            Ok(t) => match t.validate_restored() {
                Ok(()) => TreeInstance::Binary(t),
                Err(err) => {
                    return Response::error(
                        request.id.clone(),
                        "INCONSISTENT_SNAPSHOT",
                        err.to_string(),
                    );
                }
            },
            Err(e) => {
                return Response::error(
                    request.id.clone(),
                    "INVALID_PARAMS",
                    format!("failed to deserialize binary snapshot: {e} {POSITION_NOTE}"),
                );
            }
        },
        "matrix" => match serde_json::from_str::<MatrixTree>(params.data.get()) {
            Ok(t) => match t.validate_restored() {
                Ok(()) => TreeInstance::Matrix(t),
                Err(err) => {
                    return Response::error(
                        request.id.clone(),
                        "INCONSISTENT_SNAPSHOT",
                        err.to_string(),
                    );
                }
            },
            Err(e) => {
                return Response::error(
                    request.id.clone(),
                    "INVALID_PARAMS",
                    format!("failed to deserialize matrix snapshot: {e} {POSITION_NOTE}"),
                );
            }
        },
        "board_plan" if !holds_board_settings(&params.data) => {
            match serde_json::from_str::<BoardSet>(params.data.get()) {
                Ok(set) => match set.validate_restored() {
                    Ok(()) => TreeInstance::BoardSet(set),
                    Err(err) => {
                        return Response::error(
                            request.id.clone(),
                            "INCONSISTENT_SNAPSHOT",
                            err.to_string(),
                        );
                    }
                },
                Err(e) => {
                    return Response::error(
                        request.id.clone(),
                        "INVALID_PARAMS",
                        format!("failed to deserialize board plan snapshot: {e} {POSITION_NOTE}"),
                    );
                }
            }
        }
        "board_plan" => match serde_json::from_str::<BoardPlanEngine>(params.data.get()) {
            Ok(e) => match e.validate_restored() {
                Ok(()) => TreeInstance::BoardPlan(e),
                Err(err) => {
                    return Response::error(
                        request.id.clone(),
                        "INCONSISTENT_SNAPSHOT",
                        err.to_string(),
                    );
                }
            },
            Err(e) => {
                return Response::error(
                    request.id.clone(),
                    "INVALID_PARAMS",
                    format!("failed to deserialize board plan snapshot: {e} {POSITION_NOTE}"),
                );
            }
        },
        "streamline" => match serde_json::from_str::<StreamlineEngine>(params.data.get()) {
            Ok(e) => match e.validate_restored() {
                Ok(()) => TreeInstance::Streamline(e),
                Err(err) => {
                    return Response::error(
                        request.id.clone(),
                        "INCONSISTENT_SNAPSHOT",
                        err.to_string(),
                    );
                }
            },
            Err(e) => {
                return Response::error(
                    request.id.clone(),
                    "INVALID_PARAMS",
                    format!("failed to deserialize streamline snapshot: {e} {POSITION_NOTE}"),
                );
            }
        },
        other => {
            return Response::error(
                request.id.clone(),
                "INVALID_PARAMS",
                format!("unknown tree_type: {}", other),
            );
        }
    };

    state.trees.insert(params.structure, instance);
    Response::success(request.id.clone(), serde_json::json!({"restored": true}))
}

#[cfg(test)]
mod tests {
    use super::*;
    use network_engine::config::board_plan::BoardPlanConfig;
    use network_engine::config::streamline::{FreezeOnDemotion, StreamAssignmentMode};
    use network_engine::streamline::engine::StreamlineConfig;

    /// Returns one empty structure of every `TreeInstance` variant.
    fn one_of_each_structure() -> Vec<TreeInstance> {
        let board_config: BoardPlanConfig = serde_json::from_value(serde_json::json!({
            "cycle_commission": 500.0, "re_entry_enabled": true,
            "re_entry_position": "bottom", "max_cycles_per_period": 4,
            "max_cascade_depth": 10, "stall_threshold_periods": 3,
            "inactive_compression": false
        }))
        .expect("a board plan config parses");
        let streamline_config = StreamlineConfig {
            assignment_mode: StreamAssignmentMode::RoundRobin,
            enrollment_stream_choice: false,
            freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
        };
        let structures = vec![
            TreeInstance::Unilevel(UnilevelTree::new()),
            TreeInstance::Binary(BinaryTree::new()),
            TreeInstance::Matrix(MatrixTree::new(2).expect("a width-2 matrix builds")),
            TreeInstance::BoardPlan(
                BoardPlanEngine::new(2, 2, board_config, 0).expect("a 2x2 board plan builds"),
            ),
            TreeInstance::BoardSet(
                BoardSet::new(2, 2, uuid::Uuid::from_u128(1), 0).expect("a 2x2 board set builds"),
            ),
            TreeInstance::Streamline(StreamlineEngine::new(streamline_config, 0)),
        ];
        for structure in &structures {
            // A new TreeInstance variant breaks this match. Give it an arm here and build one in the list above.
            match structure {
                TreeInstance::Unilevel(_)
                | TreeInstance::Binary(_)
                | TreeInstance::Matrix(_)
                | TreeInstance::BoardPlan(_)
                | TreeInstance::BoardSet(_)
                | TreeInstance::Streamline(_) => {}
            }
        }
        structures
    }

    #[test]
    fn take_snapshot_writes_the_format_and_a_labeled_tree_type_for_every_structure() {
        for structure in one_of_each_structure() {
            let mut state = WorkerState::default();
            state.trees.insert("s".to_string(), structure);
            let request: Request = serde_json::from_str(
                r#"{"id":"t","op":"take_snapshot","params":{"structure":"s"}}"#,
            )
            .expect("a take_snapshot request parses");
            let response = serde_json::to_value(handle_take_snapshot(&state, &request))
                .expect("a response serializes");
            assert_eq!(response["result"]["format"], SNAPSHOT_FORMAT, "{response}");
            let tree_type = response["result"]["tree_type"]
                .as_str()
                .unwrap_or_else(|| panic!("take_snapshot answered {response} with no tree_type"));
            assert!(
                snapshot_label(tree_type).is_some(),
                "take_snapshot emitted tree_type {tree_type}, and snapshot_label returns None for it"
            );
        }
    }

    /// Returns the sorted top-level keys of `tree`'s serialized form.
    fn top_level_keys(tree: &impl serde::Serialize) -> Vec<String> {
        let value = serde_json::to_value(tree).expect("a tree serializes to JSON");
        let mut keys: Vec<String> = value
            .as_object()
            .expect("a tree serializes as a JSON object")
            .keys()
            .cloned()
            .collect();
        keys.sort();
        keys
    }

    /// Returns `fields` as sorted owned strings.
    fn sorted(fields: &[&str]) -> Vec<String> {
        let mut out: Vec<String> = fields.iter().map(|f| f.to_string()).collect();
        out.sort();
        out
    }

    /// Returns how many entries the value at `pointer` holds in `tree`'s serialized form.
    fn entries(tree: &impl serde::Serialize, pointer: &str) -> usize {
        let value = serde_json::to_value(tree).expect("a tree serializes to JSON");
        match value.pointer(pointer) {
            Some(serde_json::Value::Array(items)) => items.len(),
            Some(serde_json::Value::Object(items)) => items.len(),
            other => panic!("{pointer} serialized as {other:?}, not an array or object"),
        }
    }

    #[test]
    fn tree_field_lists_match_each_tree_types_snapshot() {
        assert_eq!(
            top_level_keys(&UnilevelTree::new()),
            sorted(UNILEVEL_FIELDS),
            "unilevel"
        );
        assert_eq!(
            top_level_keys(&BinaryTree::new()),
            sorted(BINARY_FIELDS),
            "binary"
        );
        let matrix = MatrixTree::new(2).expect("a width-2 matrix builds");
        assert_eq!(top_level_keys(&matrix), sorted(MATRIX_FIELDS), "matrix");
    }

    #[test]
    fn the_matrix_snapshot_field_list_has_no_tank_and_no_spillover() {
        let matrix = MatrixTree::new(2).expect("a width-2 matrix builds");
        let written = top_level_keys(&matrix);
        for field in ["holding_tank", "spillover"] {
            assert!(!MATRIX_FIELDS.contains(&field), "the list names {field}");
            assert!(
                !written.iter().any(|key| key == field),
                "the snapshot writes {field}"
            );
        }
    }

    #[test]
    fn tree_field_lists_match_each_populated_tree_types_snapshot() {
        let (root, child) = (uuid::Uuid::from_u128(1), uuid::Uuid::from_u128(2));

        let mut unilevel = UnilevelTree::new();
        unilevel.add_root(root, 100).expect("unilevel root");
        unilevel
            .add_node(child, root, root, 200)
            .expect("unilevel child");
        assert_eq!(entries(&unilevel, "/arena/nodes"), 2, "unilevel nodes");
        assert_eq!(
            top_level_keys(&unilevel),
            sorted(UNILEVEL_FIELDS),
            "populated unilevel"
        );

        let mut binary = BinaryTree::new();
        binary.add_root(root, 100).expect("binary root");
        binary
            .add_node(child, root, 0, root, 200)
            .expect("binary child");
        assert_eq!(entries(&binary, "/slots"), 2, "binary slots");
        assert_eq!(
            top_level_keys(&binary),
            sorted(BINARY_FIELDS),
            "populated binary"
        );

        let mut matrix = MatrixTree::new(2).expect("a width-2 matrix builds");
        matrix.add_root(root, 100).expect("matrix root");
        matrix
            .add_node_at(child, root, root, 0, 200)
            .expect("matrix child");
        assert_eq!(entries(&matrix, "/slots"), 2, "matrix slots");
        assert_eq!(
            top_level_keys(&matrix),
            sorted(MATRIX_FIELDS),
            "populated matrix"
        );
    }
}
