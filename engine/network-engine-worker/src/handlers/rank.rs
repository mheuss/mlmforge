use std::collections::HashMap;

use network_engine::rank::{EvaluationInputs, evaluate_ranks, structures_above_lowest_rank};
use network_engine::tree::navigator::TreeNavigator;

use super::common::{parse_params_as, refuse_unusable, require_plan, tree_type_name};
use crate::protocol::{Request, Response};
use crate::state::WorkerState;

/// Handle `evaluate_ranks` op: compute per-distributor rank for the period.
pub(crate) fn handle_evaluate_ranks(state: &WorkerState, request: &Request) -> Response {
    let plan = match require_plan(state, &request.id) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let inputs: EvaluationInputs = match parse_params_as(&request.params) {
        Ok(p) => p,
        Err(e) => return Response::error(request.id.clone(), "INVALID_PARAMS", e),
    };

    let mut navigators: HashMap<String, &dyn TreeNavigator> = HashMap::new();
    for structure_name in structures_above_lowest_rank(plan) {
        if let Err(resp) = refuse_unusable(state, structure_name, &request.id) {
            return resp;
        }
        let Some(tree) = state.trees.get(structure_name) else {
            return Response::error(
                request.id.clone(),
                "STRUCTURE_NOT_FOUND",
                format!("structure '{}' not found", structure_name),
            );
        };
        let Some(nav) = tree.as_navigator() else {
            return Response::error(
                request.id.clone(),
                "UNSUPPORTED_OP",
                format!(
                    "rank ladder references structure '{}', a {} structure, which rank evaluation does not support",
                    structure_name,
                    tree_type_name(tree)
                ),
            );
        };
        navigators.insert(structure_name.to_string(), nav);
    }

    match evaluate_ranks(plan, &navigators, &inputs) {
        Ok(result) => Response::success(request.id.clone(), &result),
        Err(e) => Response::error(request.id.clone(), "EVALUATION_ERROR", e.to_string()),
    }
}
