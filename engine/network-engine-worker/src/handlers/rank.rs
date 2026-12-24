use std::collections::{BTreeMap, HashMap};
use std::fmt;

use network_engine::config::PlanStructureId;
use network_engine::rank::{EvaluationInputs, evaluate_ranks, structures_above_lowest_rank};
use network_engine::serde_helpers::null_as_empty;
use network_engine::tree::navigator::TreeNavigator;
use serde::de;

use super::common::{parse_params_as, refuse_unusable, require_plan, tree_type_name};
use crate::protocol::{Request, Response};
use crate::state::WorkerState;

/// The part of an `evaluate_ranks` request that says where each plan structure is held.
#[derive(serde::Deserialize)]
struct RankStructures {
    #[serde(deserialize_with = "null_as_empty")]
    structures: HeldStructures,
}

/// The name each plan structure is held under.
#[derive(Default)]
struct HeldStructures(BTreeMap<PlanStructureId, String>);

impl<'de> serde::Deserialize<'de> for HeldStructures {
    fn deserialize<D: de::Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        struct Entries;

        impl<'de> de::Visitor<'de> for Entries {
            type Value = HeldStructures;

            fn expecting(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
                f.write_str("a map from plan structure id to structure name")
            }

            // A derived map keeps the last of two entries with one key.
            fn visit_map<A: de::MapAccess<'de>>(self, mut map: A) -> Result<Self::Value, A::Error> {
                let mut held = BTreeMap::new();
                while let Some((id, name)) = map.next_entry::<PlanStructureId, String>()? {
                    if held.insert(id, name).is_some() {
                        return Err(de::Error::custom(format!(
                            "plan structure {id} is in the map twice"
                        )));
                    }
                }
                Ok(HeldStructures(held))
            }
        }

        deserializer.deserialize_map(Entries)
    }
}

/// Handle `evaluate_ranks` op: compute per-distributor rank for the period.
pub(crate) fn handle_evaluate_ranks(state: &WorkerState, request: &Request) -> Response {
    let plan = match require_plan(state, &request.id) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let refuse = |code: &str, message: String| Response::error(request.id.clone(), code, message);
    let held = match parse_params_as::<RankStructures>(&request.params) {
        Ok(p) => p.structures.0,
        Err(e) => return refuse("INVALID_PARAMS", e),
    };
    let inputs: EvaluationInputs = match parse_params_as(&request.params) {
        Ok(p) => p,
        Err(e) => return refuse("INVALID_PARAMS", e),
    };
    for id in held.keys() {
        if !plan.structures.iter().any(|s| s.id() == *id) {
            return refuse(
                "PLAN_STRUCTURE_NOT_FOUND",
                format!("`structures` has plan structure {id}, and the loaded plan does not"),
            );
        }
    }

    let mut navigators: HashMap<String, &dyn TreeNavigator> = HashMap::new();
    for name in structures_above_lowest_rank(plan) {
        let Some(id) = plan
            .structures
            .iter()
            .find(|s| s.name() == name)
            .map(|s| s.id())
        else {
            return refuse(
                "PLAN_STRUCTURE_NOT_FOUND",
                format!(
                    "rank ladder references structure '{name}', which the loaded plan does not have"
                ),
            );
        };
        let Some(structure) = held.get(&id) else {
            return refuse(
                "INVALID_PARAMS",
                format!(
                    "rank ladder references structure '{name}', and `structures` has no entry for its id, {id}"
                ),
            );
        };
        if let Err(resp) = refuse_unusable(state, structure, &request.id) {
            return resp;
        }
        let Some(tree) = state.trees.get(structure) else {
            return refuse(
                "STRUCTURE_NOT_FOUND",
                format!("structure '{structure}' not found, for plan structure '{name}'"),
            );
        };
        let Some(nav) = tree.as_navigator() else {
            return refuse(
                "UNSUPPORTED_OP",
                format!(
                    "rank ladder references structure '{name}', held as '{structure}', a {} structure, which rank evaluation does not support",
                    tree_type_name(tree)
                ),
            );
        };
        navigators.insert(name.to_string(), nav);
    }

    match evaluate_ranks(plan, &navigators, &inputs) {
        Ok(result) => Response::success(request.id.clone(), &result),
        Err(e) => refuse("EVALUATION_ERROR", e.to_string()),
    }
}
