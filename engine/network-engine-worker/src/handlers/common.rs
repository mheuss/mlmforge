use network_engine::commission::PlanIdentity;
use network_engine::config::{CompensationPlan, PlanStructureId, StructureConfig};
use network_engine::tree::binary::BinaryTree;
use network_engine::tree::change::{ChangeError, StepRefusal};
use network_engine::tree::error::TreeError;
use network_engine::tree::matrix::MatrixTree;
use network_engine::tree::node::Node;
use network_engine::tree::unilevel::UnilevelTree;
use sha2::{Digest, Sha256};
use uuid::Uuid;

use crate::protocol::{Request, Response};
use crate::state::{TreeInstance, UnusableTree, WorkerState};

/// Serializable representation of a tree node for JSON responses.
///
/// Mirrors the public fields of `Node` but is owned and serializable.
/// Arena indices (parent, children) are intentionally excluded because
/// they are meaningless outside the tree.
///
/// `user_id` is stored as a `String` rather than `Uuid` because this is a
/// lightweight serialization struct that converts from the library's `Node`
/// type. A plain string is simpler than depending on uuid's serde feature
/// transitively, and the wire format is the same either way: a hyphenated
/// UUID string.
#[derive(serde::Serialize)]
pub(crate) struct NodeResponse {
    user_id: String,
    depth: u32,
    /// Unix timestamp in seconds when the user was enrolled.
    enrolled_at: i64,
}

impl NodeResponse {
    pub(crate) fn from_node(node: &Node) -> Self {
        Self {
            user_id: node.user_id.to_string(),
            depth: node.depth,
            enrolled_at: node.enrolled_at,
        }
    }
}

// --- Tree lookup helpers ---

/// The `TREE_UNUSABLE` answer for a structure that stopped serving calls.
pub(crate) fn unusable_response(request_id: &str, structure: &str, u: &UnusableTree) -> Response {
    let step = u
        .phase
        .as_deref()
        .map(|ph| format!(" at {ph}"))
        .unwrap_or_default();
    let event = u
        .event_id
        .as_deref()
        .map(|e| format!(", event {e}"))
        .unwrap_or_default();
    Response::error(
        request_id.to_string(),
        "TREE_UNUSABLE",
        format!(
            "structure '{structure}' is unusable: {}{step}{event}",
            u.cause
        ),
    )
}

/// Refuses a structure that stopped serving calls.
pub(crate) fn refuse_unusable(
    state: &WorkerState,
    structure: &str,
    request_id: &str,
) -> Result<(), Response> {
    match state.unusable.get(structure) {
        Some(u) => Err(unusable_response(request_id, structure, u)),
        None => Ok(()),
    }
}

/// The `TREE_EXISTS` message for `structure`, naming the unusable tree when there is one.
pub(crate) fn tree_exists_message(
    state: &WorkerState,
    structure: &str,
    otherwise: String,
) -> String {
    if state.unusable.contains_key(structure) {
        format!(
            "structure '{structure}' is held by an unusable tree; drop it with drop_structure to clear it"
        )
    } else {
        otherwise
    }
}

/// Reads the "structure" param and looks up the named tree.
pub(crate) fn get_tree<'a>(
    state: &'a WorkerState,
    params: &serde_json::Value,
    request_id: &str,
) -> Result<&'a TreeInstance, Response> {
    let structure = params
        .get("structure")
        .and_then(|v| v.as_str())
        .ok_or_else(|| {
            Response::error(
                request_id.to_string(),
                "MISSING_PARAM",
                "missing structure name",
            )
        })?;
    refuse_unusable(state, structure, request_id)?;
    state.trees.get(structure).ok_or_else(|| {
        Response::error(
            request_id.to_string(),
            "STRUCTURE_NOT_FOUND",
            format!("structure '{}' not found", structure),
        )
    })
}

/// Maps a `TreeError` to a `Response` with an appropriate error code.
pub(crate) fn tree_error_to_response(request_id: &str, e: TreeError) -> Response {
    Response::error(request_id.to_string(), tree_error_code(&e), e.to_string())
}

/// The wire code for a `TreeError`.
pub(crate) fn tree_error_code(e: &TreeError) -> &'static str {
    match e {
        TreeError::PositionOccupied { .. } => "POSITION_OCCUPIED",
        TreeError::PositionOutOfRange { .. } | TreeError::PositionBeyondWidth { .. } => {
            "INVALID_POSITION"
        }
        TreeError::UserNotFound(_) => "USER_NOT_FOUND",
        TreeError::UserAlreadyExists(_) => "USER_ALREADY_EXISTS",
        TreeError::RootAlreadyExists => "ROOT_ALREADY_EXISTS",
        TreeError::HasChildren(_, _) => "HAS_CHILDREN",
        TreeError::InvalidWidth(_) => "INVALID_WIDTH",
        TreeError::TreeEmpty => "TREE_EMPTY",
        TreeError::CannotRemoveRoot => "CANNOT_REMOVE_ROOT",
        TreeError::SponsorNotFound(_) => "SPONSOR_NOT_FOUND",
        TreeError::UnsupportedSpillover => "UNSUPPORTED_SPILLOVER",
        TreeError::SponsorlessWithRecruits { .. } => "SPONSORLESS_WITH_RECRUITS",
        TreeError::SponsorCycle { .. } => "SPONSOR_CYCLE",
        TreeError::NilUserId => "NIL_USER_ID",
    }
}

/// Maps a `ChangeError` to a `Response` with its wire code.
pub(crate) fn change_error_to_response(request_id: &str, e: ChangeError) -> Response {
    let rid = request_id.to_string();
    match e {
        ChangeError::StepRefused {
            index,
            kind,
            reason,
        } => {
            let rule = match &reason {
                StepRefusal::Tree(t) => tree_error_code(t),
                other => other
                    .rule_code()
                    .unwrap_or_else(|| panic!("rule_code returned None for {other:?}")),
            };
            Response::error(
                rid,
                "CHANGE_STEP_REFUSED",
                format!("step {index} ({kind}) refused: {rule}: {reason}"),
            )
        }
        ChangeError::FinalStateRefused { .. } => {
            Response::error(rid, "CHANGE_FINAL_STATE_REFUSED", e.to_string())
        }
        ChangeError::SponsorlessNonRoot { .. } => {
            Response::error(rid, "SPONSORLESS_NON_ROOT", e.to_string())
        }
        ChangeError::RestoreFailed { .. } => Response::error(rid, "TREE_UNUSABLE", e.to_string()),
    }
}

// --- Plan handler ---

/// `sha256:<64 lowercase hex>`, matching `internal/networkengine/plan_hash.go`
/// and the CHECK on the `commission_runs` table.
///
/// Formats the digest a byte at a time. sha2 0.11 returns a
/// `hybrid_array::Array`, which does not implement `LowerHex`, so the `{:x}`
/// idiom that works on 0.10's `generic-array` does not compile.
fn sha256_hex(bytes: &[u8]) -> String {
    use std::fmt::Write;

    let digest = Sha256::digest(bytes);
    let mut hex = String::with_capacity(64);
    for byte in digest {
        write!(hex, "{byte:02x}").expect("writing to a String cannot fail");
    }
    format!("sha256:{hex}")
}

/// Deserialize `params` as `T`, naming the field path in the error.
pub(crate) fn parse_params_as<T: serde::de::DeserializeOwned>(
    params: &serde_json::value::RawValue,
) -> Result<T, String> {
    // Re-parsing with path tracking costs more, so only a failed parse does it.
    serde_json::from_str(params.get()).map_err(|plain| {
        let mut deserializer = serde_json::Deserializer::from_str(params.get());
        match serde_path_to_error::deserialize::<_, T>(&mut deserializer) {
            Err(pathed) => pathed.to_string(),
            Ok(_) => plain.to_string(),
        }
    })
}

/// A plan's version, read without the rest of the plan.
#[derive(serde::Deserialize)]
#[serde(expecting = "a compensation plan")]
struct PlanVersion {
    version: u32,
}

/// The parts of a plan that say which structure has a bad ID.
#[derive(serde::Deserialize)]
struct PlanStructures {
    structures: Vec<PlanStructure>,
}

#[derive(serde::Deserialize)]
struct PlanStructure {
    config: PlanStructureLabels,
}

#[derive(serde::Deserialize)]
struct PlanStructureLabels {
    #[serde(default)]
    id: Option<serde_json::Value>,
    #[serde(default)]
    name: Option<serde_json::Value>,
}

/// Describe the first structure whose ID is missing or malformed.
///
/// Returns `None` for a plan this cannot read.
fn structure_id_problem(plan: &str) -> Option<String> {
    let plan: PlanStructures = serde_json::from_str(plan).ok()?;
    plan.structures.iter().enumerate().find_map(|(i, s)| {
        let structure = match &s.config.name {
            Some(serde_json::Value::String(name)) if !name.is_empty() => {
                format!("structure {name:?}")
            }
            _ => format!("structures[{i}]"),
        };
        match &s.config.id {
            None => Some(format!(
                "{structure} has no `id`. If an earlier version of this plan has this structure, \
                 copy its `id`. If the structure is new, give it a new UUID."
            )),
            Some(serde_json::Value::String(id)) if PlanStructureId::parse(id).is_some() => None,
            // Debug form escapes characters that would not show.
            Some(serde_json::Value::String(id)) => Some(format!(
                "{structure} has `id` {id:?}; it takes {}",
                PlanStructureId::FORM
            )),
            Some(id) => Some(format!(
                "{structure} has `id` {id}; it takes {}",
                PlanStructureId::FORM
            )),
        }
    })
}

pub(crate) fn handle_load_plan(state: &mut WorkerState, request: &Request) -> Response {
    // The version comes first. Another version may have another shape, and a
    // complaint about its shape would hide the real reason it is refused.
    match parse_params_as::<PlanVersion>(&request.params) {
        Ok(PlanVersion { version: 2 }) => {}
        Ok(PlanVersion { version }) => {
            return Response::error(
                request.id.clone(),
                "UNSUPPORTED_PLAN_VERSION",
                format!("unsupported plan version {version}: this engine supports plan version 2"),
            );
        }
        Err(e) => {
            return Response::error(
                request.id.clone(),
                "INVALID_PLAN",
                format!("failed to deserialize plan: {e}"),
            );
        }
    }
    if let Some(problem) = structure_id_problem(request.params.get()) {
        return Response::error(
            request.id.clone(),
            "INVALID_PLAN",
            format!("plan failed validation: {problem}"),
        );
    }
    match parse_params_as::<CompensationPlan>(&request.params) {
        Ok(mut plan) => {
            // The engine is the system of record for money and does not trust
            // that the upstream Go schema pipeline ran (HEU-517). Gate the plan
            // here before storing it.
            if let Err(e) = plan.validate() {
                return Response::error(
                    request.id.clone(),
                    "INVALID_PLAN",
                    format!("plan failed validation: {}", e),
                );
            }
            // Hash the bytes the worker actually received, not a
            // re-serialization of the parsed plan. `request.params` is a
            // RawValue, so `.get()` is the exact byte sequence the caller
            // sent, which is what `internal/networkengine/plan_hash.go`
            // hashes on the Go side.
            //
            // Computed here rather than earlier so a plan that fails the
            // version check or validation above leaves the previous identity
            // untouched.
            let hash = sha256_hex(request.params.get().as_bytes());
            let identity = PlanIdentity {
                name: plan.name.clone(),
                version: plan.version,
                hash: hash.clone(),
            };
            state.plan_identity = Some(identity);
            state.plan = Some(plan);
            Response::success(
                request.id.clone(),
                serde_json::json!({"loaded": true, "plan": {"hash": hash}}),
            )
        }
        Err(e) => Response::error(
            request.id.clone(),
            "INVALID_PLAN",
            format!("failed to deserialize plan: {}", e),
        ),
    }
}

// --- Require helpers for commission handlers ---

/// The identity of the plan `require_plan` returns.
///
/// `handle_load_plan` sets both together, so an absent identity with a present
/// plan is a bug in this crate rather than a caller error. It is reported as
/// INTERNAL_ERROR for that reason: a caller cannot fix it and should not be
/// told to retry.
pub(crate) fn require_plan_identity<'a>(
    state: &'a WorkerState,
    request_id: &str,
) -> Result<&'a PlanIdentity, Response> {
    state.plan_identity.as_ref().ok_or_else(|| {
        Response::error(
            request_id.to_string(),
            "INTERNAL_ERROR",
            "a plan is loaded but its identity is missing".to_string(),
        )
    })
}

pub(crate) fn require_plan<'a>(
    state: &'a WorkerState,
    request_id: &str,
) -> Result<&'a CompensationPlan, Response> {
    state
        .plan
        .as_ref()
        .ok_or_else(|| Response::error(request_id.to_string(), "NO_PLAN", "no plan loaded"))
}

/// The `PLAN_STRUCTURE_NOT_FOUND` answer for an ID that names no `wanted` structure in `plan`.
pub(crate) fn plan_structure_not_found(
    plan: &CompensationPlan,
    id: PlanStructureId,
    wanted: &str,
    request_id: &str,
) -> Response {
    let message = match plan.structures.iter().find(|s| s.id() == id) {
        Some(found) => format!(
            "plan structure {id} ('{}') is a {} structure, not a {wanted} structure",
            found.name(),
            plan_type_name(found)
        ),
        None => format!("the loaded plan has no structure with id {id}"),
    };
    Response::error(request_id.to_string(), "PLAN_STRUCTURE_NOT_FOUND", message)
}

/// The type of a plan structure, in words an error message can use.
fn plan_type_name(structure: &StructureConfig) -> &'static str {
    match structure {
        StructureConfig::Unilevel(_) => "unilevel",
        StructureConfig::Binary(_) => "binary",
        StructureConfig::Matrix(_) => "matrix",
        StructureConfig::Stairstep(_) => "stairstep",
        StructureConfig::Generation(_) => "generation",
        StructureConfig::Streamline(_) => "streamline",
        StructureConfig::BoardPlan(_) => "board plan",
    }
}

/// Returns the wire name of a tree instance's structure type. Used to phrase
/// tree-type-mismatch errors as expected-vs-actual.
pub(crate) fn tree_type_name(tree: &TreeInstance) -> &'static str {
    match tree {
        TreeInstance::Unilevel(_) => "unilevel",
        TreeInstance::Binary(_) => "binary",
        TreeInstance::Matrix(_) => "matrix",
        TreeInstance::BoardPlan(_) | TreeInstance::BoardSet(_) => "board plan",
        TreeInstance::Streamline(_) => "streamline",
    }
}

pub(crate) fn require_unilevel_tree<'a>(
    state: &'a WorkerState,
    name: &str,
    request_id: &str,
) -> Result<&'a UnilevelTree, Response> {
    refuse_unusable(state, name, request_id)?;
    match state.trees.get(name) {
        Some(TreeInstance::Unilevel(t)) => Ok(t),
        Some(other) => Err(Response::error(
            request_id.to_string(),
            "INVALID_PARAMS",
            format!(
                "structure '{}' is a {} tree, not a unilevel tree",
                name,
                tree_type_name(other)
            ),
        )),
        None => Err(Response::error(
            request_id.to_string(),
            "STRUCTURE_NOT_FOUND",
            format!("structure '{}' not found", name),
        )),
    }
}

pub(crate) fn require_binary_tree<'a>(
    state: &'a WorkerState,
    name: &str,
    request_id: &str,
) -> Result<&'a BinaryTree, Response> {
    refuse_unusable(state, name, request_id)?;
    match state.trees.get(name) {
        Some(TreeInstance::Binary(t)) => Ok(t),
        Some(other) => Err(Response::error(
            request_id.to_string(),
            "INVALID_PARAMS",
            format!(
                "structure '{}' is a {} tree, not a binary tree",
                name,
                tree_type_name(other)
            ),
        )),
        None => Err(Response::error(
            request_id.to_string(),
            "STRUCTURE_NOT_FOUND",
            format!("structure '{}' not found", name),
        )),
    }
}

pub(crate) fn require_matrix_tree<'a>(
    state: &'a WorkerState,
    name: &str,
    request_id: &str,
) -> Result<&'a MatrixTree, Response> {
    refuse_unusable(state, name, request_id)?;
    match state.trees.get(name) {
        Some(TreeInstance::Matrix(t)) => Ok(t),
        Some(other) => Err(Response::error(
            request_id.to_string(),
            "INVALID_PARAMS",
            format!(
                "structure '{}' is a {} tree, not a matrix tree",
                name,
                tree_type_name(other)
            ),
        )),
        None => Err(Response::error(
            request_id.to_string(),
            "STRUCTURE_NOT_FOUND",
            format!("structure '{}' not found", name),
        )),
    }
}

// --- Param parsing helpers ---

/// Extracts the "structure" field as a `String` from parsed params.
pub(crate) fn extract_structure_name(
    params: &serde_json::Value,
    request_id: &str,
) -> Result<String, Response> {
    params
        .get("structure")
        .and_then(|v| v.as_str())
        .map(|s| s.to_string())
        .ok_or_else(|| {
            Response::error(
                request_id.to_string(),
                "MISSING_PARAM",
                "missing structure name",
            )
        })
}

/// Parses the raw params into a `serde_json::Value` for handlers that access
/// individual fields by name. Returns an error response if the params are not
/// valid JSON or not a JSON object.
pub(crate) fn parse_params(request: &Request) -> Result<serde_json::Value, Response> {
    let value: serde_json::Value = serde_json::from_str(request.params.get()).map_err(|e| {
        Response::error(
            request.id.clone(),
            "INVALID_PARAMS",
            format!("params is not valid JSON: {}", e),
        )
    })?;
    if !value.is_object() {
        return Err(Response::error(
            request.id.clone(),
            "INVALID_PARAMS",
            "params must be a JSON object",
        ));
    }
    Ok(value)
}

pub(crate) fn parse_uuid(
    params: &serde_json::Value,
    field: &str,
    request_id: &str,
) -> Result<Uuid, Response> {
    let s = params.get(field).and_then(|v| v.as_str()).ok_or_else(|| {
        Response::error(
            request_id.to_string(),
            "MISSING_PARAM",
            format!("missing {}", field),
        )
    })?;
    Uuid::parse_str(s).map_err(|e| {
        Response::error(
            request_id.to_string(),
            "INVALID_UUID",
            format!("invalid {}: {}", field, e),
        )
    })
}

/// Parses an optional u32 parameter from the request params.
///
/// Returns `Ok(None)` when the field is absent, `Ok(Some(n))` on success,
/// and `Err(Response)` when the field is present but not a valid u32.
pub(crate) fn parse_u32_param(
    params: &serde_json::Value,
    field: &str,
    request_id: &str,
) -> Result<Option<u32>, Response> {
    match params.get(field) {
        None => Ok(None),
        Some(v) => {
            let n = v.as_u64().ok_or_else(|| {
                Response::error(
                    request_id.to_string(),
                    "INVALID_PARAMS",
                    format!("{} must be a non-negative integer", field),
                )
            })?;
            let n = u32::try_from(n).map_err(|_| {
                Response::error(
                    request_id.to_string(),
                    "INVALID_PARAMS",
                    format!("{} value {} exceeds u32 range", field, n),
                )
            })?;
            Ok(Some(n))
        }
    }
}

/// One sample of each listed variant.
#[cfg(test)]
macro_rules! every_variant {
    ($($pattern:pat => $sample:expr),+ $(,)?) => {{
        let samples = vec![$({
            let sample = $sample;
            assert!(matches!(&sample, $pattern), "row does not match its pattern: {sample:?}");
            sample
        }),+];
        for sample in &samples {
            match sample {
                $($pattern => {})+
            }
        }
        samples
    }};
}
#[cfg(test)]
pub(crate) use every_variant;

#[cfg(test)]
mod tests {
    use super::*;
    use network_engine::tree::change::{FinalCheck, StepKind};

    #[derive(Debug, serde::Deserialize)]
    struct Volumes {
        #[allow(dead_code)]
        volume: Vec<network_engine::commission::VolumeSource>,
    }

    #[derive(Debug, serde::Deserialize)]
    struct Overrides {
        #[allow(dead_code)]
        overrides: Vec<network_engine::config::stairstep::MinOverride>,
    }

    fn raw(text: &str) -> Box<serde_json::value::RawValue> {
        serde_json::value::RawValue::from_string(text.to_string()).unwrap()
    }

    #[test]
    fn parse_params_as_gives_the_plain_error_with_its_path_in_front() {
        let text =
            r#"{"volume":[{"source_id":"00000000-0000-0000-0000-000000000001","cv_amount":1e15}]}"#;
        let plain = serde_json::from_str::<Volumes>(text)
            .unwrap_err()
            .to_string();
        let pathed = parse_params_as::<Volumes>(&raw(text)).unwrap_err();
        assert_eq!(pathed, format!("volume[0].cv_amount: {plain}"));
    }

    #[test]
    fn parse_params_as_leaves_out_an_empty_path() {
        let err = parse_params_as::<Volumes>(&raw("{}")).unwrap_err();
        assert!(err.starts_with("missing field `volume`"), "{err}");
    }

    #[test]
    fn parse_params_as_stops_a_value_error_path_at_the_tagged_enum_element() {
        let err =
            parse_params_as::<Overrides>(&raw(r#"{"overrides":[{"type":"rate","value":1e15}]}"#))
                .unwrap_err();
        assert!(err.starts_with("overrides[0]: "), "{err}");
        assert!(err.contains("below 10^15"), "{err}");
    }

    #[test]
    fn a_sponsorless_removal_maps_to_its_own_wire_code() {
        let e = TreeError::SponsorlessWithRecruits {
            user_id: Uuid::nil(),
            surviving_sponsored: 2,
        };

        let response = tree_error_to_response("req-1", e);

        assert_eq!(
            response.error.as_ref().unwrap().code,
            "SPONSORLESS_WITH_RECRUITS"
        );
    }

    #[test]
    fn a_sponsorless_removal_scopes_both_facts_to_this_removal() {
        let e = TreeError::SponsorlessWithRecruits {
            user_id: Uuid::nil(),
            surviving_sponsored: 2,
        };

        let message = tree_error_to_response("req-1", e)
            .error
            .as_ref()
            .unwrap()
            .message
            .clone();

        assert!(
            message.contains("survives this removal"),
            "the absent sponsor is absent from this batch, not from the tree: {message}"
        );
        assert!(
            message.contains("outlive it"),
            "the count is of recruits outliving this batch, not of all recruits: {message}"
        );
    }

    #[test]
    fn a_sponsor_cycle_maps_to_its_own_wire_code() {
        let e = TreeError::SponsorCycle {
            user_id: Uuid::nil(),
            bound: 7,
        };

        let response = tree_error_to_response("req-1", e);

        assert_eq!(response.error.as_ref().unwrap().code, "SPONSOR_CYCLE");
    }

    #[test]
    fn a_nil_user_id_maps_to_its_own_wire_code() {
        let response = tree_error_to_response("req-1", TreeError::NilUserId);

        assert_eq!(response.error.as_ref().unwrap().code, "NIL_USER_ID");
    }

    #[test]
    fn a_sponsor_cycle_reports_the_bound_it_exhausted() {
        let e = TreeError::SponsorCycle {
            user_id: Uuid::nil(),
            bound: 7,
        };

        let message = tree_error_to_response("req-1", e)
            .error
            .as_ref()
            .unwrap()
            .message
            .clone();

        assert!(
            message.contains("within 7 steps"),
            "a reader cannot tell a cycle from a wrong bound unless the bound is printed: {message}"
        );
    }

    fn wire(resp: &Response) -> (String, String) {
        let v = serde_json::to_value(resp).unwrap();
        (
            v["error"]["code"].as_str().unwrap_or("").to_string(),
            v["error"]["message"].as_str().unwrap_or("").to_string(),
        )
    }

    #[test]
    fn parse_uuid_refuses_a_missing_id_and_a_malformed_one() {
        for (field, params, want_code, want_message) in [
            (
                "sponsor_id",
                serde_json::json!({"structure": "t"}),
                "MISSING_PARAM",
                "missing sponsor_id",
            ),
            (
                "user_id",
                serde_json::json!({"structure": "t", "user_id": "not-a-uuid"}),
                "INVALID_UUID",
                "invalid user_id: ",
            ),
        ] {
            let (code, message) = wire(&parse_uuid(&params, field, "r").unwrap_err());

            assert_eq!(code, want_code, "{params}");
            assert!(message.starts_with(want_message), "{message}");
        }
    }

    fn id(n: u128) -> Uuid {
        Uuid::from_u128(0x5a5a_0000_0000_0000_0000_0000_0000_0000 + n)
    }

    #[test]
    fn step_refused_names_the_step_kind_and_rule_code() {
        let e = ChangeError::StepRefused {
            index: 2,
            kind: StepKind::Move,
            reason: StepRefusal::Tree(TreeError::PositionOccupied {
                user_id: id(7),
                position: 1,
            }),
        };

        let (code, message) = wire(&change_error_to_response("r", e));

        assert_eq!(code, "CHANGE_STEP_REFUSED");
        assert!(message.contains("step 2 (move)"), "{message}");
        assert!(message.contains("POSITION_OCCUPIED"), "{message}");
    }

    #[test]
    fn each_rule_refusal_names_its_own_code() {
        let (u, p) = (id(11), id(12));
        let cases = [
            (StepRefusal::PositionRequired(u), "POSITION_REQUIRED"),
            (
                StepRefusal::PositionNotAllowed {
                    parent_id: u,
                    position: 3,
                },
                "POSITION_NOT_ALLOWED",
            ),
            (
                StepRefusal::TargetInsideOwnSubtree {
                    user_id: u,
                    parent_id: p,
                },
                "TARGET_INSIDE_OWN_SUBTREE",
            ),
            (StepRefusal::RootCannotMove(u), "ROOT_CANNOT_MOVE"),
            (StepRefusal::RootCannotDetach(u), "ROOT_CANNOT_DETACH"),
            (
                StepRefusal::RootCannotTakeSponsor(u),
                "ROOT_CANNOT_TAKE_SPONSOR",
            ),
            (StepRefusal::SponsorIsSelf(u), "SPONSOR_IS_SELF"),
            (
                StepRefusal::SponsorCycle {
                    user_id: u,
                    sponsor_id: p,
                },
                "SPONSOR_CYCLE_WOULD_FORM",
            ),
            (
                StepRefusal::DetachedUserCannotBePlaced(u),
                "DETACHED_USER_CANNOT_BE_PLACED",
            ),
        ];
        let mut seen = std::collections::HashSet::new();

        for (reason, expected) in cases {
            // No wildcard arm: a new StepRefusal variant must get a row above.
            match &reason {
                StepRefusal::Tree(_) => {
                    unreachable!("Tree refusal in the rule-code table: {reason:?}")
                }
                StepRefusal::PositionRequired(_)
                | StepRefusal::PositionNotAllowed { .. }
                | StepRefusal::TargetInsideOwnSubtree { .. }
                | StepRefusal::RootCannotMove(_)
                | StepRefusal::RootCannotDetach(_)
                | StepRefusal::RootCannotTakeSponsor(_)
                | StepRefusal::SponsorIsSelf(_)
                | StepRefusal::SponsorCycle { .. }
                | StepRefusal::DetachedUserCannotBePlaced(_) => {}
            }
            let e = ChangeError::StepRefused {
                index: 0,
                kind: StepKind::Place,
                reason,
            };
            let (code, message) = wire(&change_error_to_response("r", e));

            assert_eq!(code, "CHANGE_STEP_REFUSED", "{expected}");
            assert!(message.contains(expected), "{expected}: {message}");
            assert!(message.contains(&u.to_string()), "{expected}: {message}");
            assert!(seen.insert(expected), "{expected} appears twice");
        }
    }

    /// Whether a change step can break this tree rule.
    fn a_step_can_raise(e: &TreeError) -> bool {
        match e {
            TreeError::UserNotFound(_)
            | TreeError::UserAlreadyExists(_)
            | TreeError::PositionBeyondWidth { .. }
            | TreeError::HasChildren(..)
            | TreeError::RootAlreadyExists
            | TreeError::PositionOccupied { .. }
            | TreeError::SponsorNotFound(_)
            | TreeError::NilUserId => true,
            TreeError::InvalidWidth(_)
            | TreeError::PositionOutOfRange { .. }
            | TreeError::TreeEmpty
            | TreeError::CannotRemoveRoot
            | TreeError::UnsupportedSpillover
            | TreeError::SponsorlessWithRecruits { .. }
            | TreeError::SponsorCycle { .. } => false,
        }
    }

    #[test]
    fn the_shared_rule_list_matches_the_rules_a_step_can_break() {
        let (u, p) = (id(41), id(42));
        let tree_rules = every_variant! {
            TreeError::UserNotFound(_) => TreeError::UserNotFound(u),
            TreeError::UserAlreadyExists(_) => TreeError::UserAlreadyExists(u),
            TreeError::PositionOutOfRange { .. } => TreeError::PositionOutOfRange {
                user_id: u,
                position: 1,
                child_count: 0,
            },
            TreeError::PositionBeyondWidth { .. } => TreeError::PositionBeyondWidth {
                user_id: u,
                position: 3,
                width: 3,
            },
            TreeError::HasChildren(..) => TreeError::HasChildren(u, 1),
            TreeError::RootAlreadyExists => TreeError::RootAlreadyExists,
            TreeError::PositionOccupied { .. } => TreeError::PositionOccupied {
                user_id: u,
                position: 0,
            },
            TreeError::InvalidWidth(_) => TreeError::InvalidWidth(1),
            TreeError::TreeEmpty => TreeError::TreeEmpty,
            TreeError::CannotRemoveRoot => TreeError::CannotRemoveRoot,
            TreeError::SponsorNotFound(_) => TreeError::SponsorNotFound(u),
            TreeError::UnsupportedSpillover => TreeError::UnsupportedSpillover,
            TreeError::SponsorlessWithRecruits { .. } => TreeError::SponsorlessWithRecruits {
                user_id: u,
                surviving_sponsored: 1,
            },
            TreeError::SponsorCycle { .. } => TreeError::SponsorCycle {
                user_id: u,
                bound: 7,
            },
            TreeError::NilUserId => TreeError::NilUserId,
        };
        let step_rules = every_variant! {
            StepRefusal::Tree(_) => StepRefusal::Tree(TreeError::NilUserId),
            StepRefusal::PositionRequired(_) => StepRefusal::PositionRequired(u),
            StepRefusal::PositionNotAllowed { .. } => StepRefusal::PositionNotAllowed {
                parent_id: p,
                position: 0,
            },
            StepRefusal::TargetInsideOwnSubtree { .. } => StepRefusal::TargetInsideOwnSubtree {
                user_id: u,
                parent_id: p,
            },
            StepRefusal::RootCannotMove(_) => StepRefusal::RootCannotMove(u),
            StepRefusal::RootCannotDetach(_) => StepRefusal::RootCannotDetach(u),
            StepRefusal::RootCannotTakeSponsor(_) => StepRefusal::RootCannotTakeSponsor(u),
            StepRefusal::SponsorIsSelf(_) => StepRefusal::SponsorIsSelf(u),
            StepRefusal::SponsorCycle { .. } => StepRefusal::SponsorCycle {
                user_id: u,
                sponsor_id: p,
            },
            StepRefusal::DetachedUserCannotBePlaced(_) => {
                StepRefusal::DetachedUserCannotBePlaced(u)
            }
        };
        let engine: std::collections::BTreeSet<&str> = tree_rules
            .iter()
            .filter(|e| a_step_can_raise(e))
            .map(tree_error_code)
            .chain(
                step_rules
                    .iter()
                    .filter(|r| !matches!(r, StepRefusal::Tree(_)))
                    .map(|r| r.rule_code().expect("rule_code() returned None")),
            )
            .collect();

        let listed: Vec<String> = serde_json::from_str(include_str!(
            "../../../testdata/contracts/lists/change_step_rules.json"
        ))
        .unwrap();

        assert_eq!(listed, engine.into_iter().collect::<Vec<_>>());
    }

    #[test]
    fn final_state_refused_names_the_check_and_users() {
        for (check, word) in [
            (FinalCheck::Orphan, "orphan"),
            (FinalCheck::SlotMap, "slot map"),
        ] {
            let e = ChangeError::FinalStateRefused {
                check,
                users: vec![id(21)],
            };

            let (code, message) = wire(&change_error_to_response("r", e));

            assert_eq!(code, "CHANGE_FINAL_STATE_REFUSED");
            assert!(message.contains(word), "{message}");
            assert!(message.contains(&id(21).to_string()), "{message}");
        }
    }

    #[test]
    fn sponsorless_non_root_names_the_user_and_step() {
        let e = ChangeError::SponsorlessNonRoot {
            user_id: id(31),
            step_index: 0,
        };

        let (code, message) = wire(&change_error_to_response("r", e));

        assert_eq!(code, "SPONSORLESS_NON_ROOT");
        assert!(message.contains(&id(31).to_string()), "{message}");
        assert!(message.contains("step 0"), "{message}");
    }

    #[test]
    fn restore_failed_answers_tree_unusable_with_the_refusal() {
        let e = ChangeError::RestoreFailed {
            failed_step: Some((3, StepKind::DetachNode)),
            refusal: Some("step 3 (detach_node) refused: cannot detach the root".into()),
            detail: "slot 9 holds no node".into(),
        };

        let (code, message) = wire(&change_error_to_response("r", e));

        assert_eq!(code, "TREE_UNUSABLE");
        assert!(message.contains("from step 3 (detach_node)"), "{message}");
        assert!(message.contains("cannot detach the root"), "{message}");
        assert!(message.contains("slot 9 holds no node"), "{message}");
    }
}
