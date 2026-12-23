//! Streamline commission configuration types.
//!
//! Streamline plans use linear chains where rank determines earning
//! position, not just percentage. Dynamic compression skips distributors
//! who don't meet their level's rank threshold. Higher ranks can unlock
//! additional streams, each an independent commission chain.

use crate::decimal::AuthoredDec;
use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};

/// Streamline commission configuration.
///
/// Linear chains where rank determines earning position, not just
/// percentage. Dynamic compression skips distributors who don't meet
/// their level's rank threshold. The `levels` table defines minimum
/// rank requirements and commission percentages (fractions in `[0, 1]`)
/// for each depth level. Optional multi-stream support allows
/// higher-ranked distributors to earn on multiple independent chains.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct StreamlineCommissionConfig {
    /// Per-structure CV override. None uses the plan-level multiplier
    /// from `VolumeConfig`.
    pub volume_to_dollar_multiplier: Option<AuthoredDec>,

    /// Maximum chain depth for commission payments.
    #[serde(rename = "commissionable_depth")]
    pub max_depth: u8,

    /// Dynamic compression table.
    ///
    /// Each entry defines a level with its minimum rank requirement
    /// and commission percentage, a fraction in `[0, 1]`. Levels are
    /// ordered by position
    /// (level 1 first). Non-decreasing rank thresholds. Higher levels
    /// require higher ranks.
    #[serde(rename = "dynamic_compression")]
    pub levels: Vec<StreamlineLevel>,

    /// Multi-stream configuration. None means single stream only.
    #[serde(rename = "streams")]
    pub stream_config: Option<StreamConfig>,
}

/// One level in the streamline dynamic compression table.
///
/// Each level has its own minimum rank requirement. Higher levels
/// require higher ranks. Distributors below the minimum rank for
/// their level are dynamically compressed (skipped). Non-decreasing
/// rank thresholds across the levels vector.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct StreamlineLevel {
    /// The level number (1-indexed).
    ///
    /// Preserved from the Go translation layer. The Go side converts
    /// the map-keyed YAML format into a sorted vector and includes
    /// the level number on each entry.
    pub level: u8,

    /// Minimum rank required to earn at this level.
    ///
    /// Distributors below this rank are dynamically compressed
    /// (skipped).
    pub min_rank: String,

    /// Commission rate for this level, as a fraction in `[0, 1]`
    /// where 1.0 = 100%.
    ///
    /// 0.05 means 5%, not a whole-number percent. Streamline pays
    /// `dollar = CV * volume_to_dollar_multiplier * percent`, so a
    /// 0.05 level on 100 CV at multiplier 1.0 pays 5.00.
    /// `CompensationPlan::validate` rejects out-of-range values on
    /// the `load_plan` path (HEU-517).
    pub percent: AuthoredDec,
}

/// Multi-stream configuration for streamline plans.
///
/// Higher ranks earn additional streams, each an independent commission chain.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct StreamConfig {
    /// Rank name to number of additional streams unlocked at that rank.
    ///
    /// Whether these counts are cumulative or absolute is undecided.
    /// Cumulative means "silver" unlocking 1 and "gold" unlocking 2
    /// gives a gold distributor 1 + 2 = 3 additional streams. Absolute
    /// gives 2.
    ///
    /// Nothing reads these values yet. This engine is rank-agnostic.
    /// `expand_streams` and `update_stream_allowance` take a
    /// pre-computed `total_allowed`. Go carries and validates this map
    /// but does not resolve it to a total.
    ///
    /// Decide when the rank-to-total resolver is built, driven by a real
    /// plan. Do not assume either reading before then. See HEU-558.
    #[serde(rename = "additional_per_rank")]
    pub additional_streams: BTreeMap<String, u8>,

    /// How new enrollees are assigned to streams.
    pub assignment_mode: StreamAssignmentMode,

    /// When true, new enrollees can choose which of their sponsor's
    /// streams to join. When false, assignment is automatic.
    #[serde(rename = "per_enrollment_choice")]
    pub enrollment_stream_choice: bool,

    /// What a demotion does to the owner's excess streams.
    pub freeze_on_demotion: FreezeOnDemotion,
}

/// How new enrollees are assigned to a sponsor's streams.
///
/// Two assignment strategies with different distribution
/// characteristics. Sponsor stream is simple and predictable.
/// Round robin balances stream sizes automatically.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum StreamAssignmentMode {
    /// New enrollees join their sponsor's primary stream.
    ///
    /// Simple and predictable. All new enrollees go to the same
    /// stream unless manually moved.
    SponsorStream,

    /// New enrollees are distributed across the sponsor's streams
    /// evenly.
    ///
    /// Balances stream sizes automatically. Reduces manual management.
    RoundRobin,
}

/// What a demotion does to the owner's streams beyond their new allowance.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum FreezeOnDemotion {
    /// The owner is withheld from earning and recruiting in each excess stream.
    #[default]
    FreezeOwner,
    /// A demotion changes nothing in the owner's streams.
    NoEffect,
}

impl<'de> Deserialize<'de> for FreezeOnDemotion {
    fn deserialize<D: serde::Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        struct Named;
        impl<'de> serde::de::Visitor<'de> for Named {
            type Value = FreezeOnDemotion;

            fn expecting(&self, f: &mut std::fmt::Formatter) -> std::fmt::Result {
                f.write_str(r#"freeze_on_demotion as "freeze_owner" or "no_effect""#)
            }

            fn visit_str<E: serde::de::Error>(self, value: &str) -> Result<Self::Value, E> {
                match value {
                    "freeze_owner" => Ok(FreezeOnDemotion::FreezeOwner),
                    "no_effect" => Ok(FreezeOnDemotion::NoEffect),
                    other => Err(E::custom(format!(
                        r#"freeze_on_demotion is {other:?}; it takes "freeze_owner" or "no_effect""#
                    ))),
                }
            }

            fn visit_bool<E: serde::de::Error>(self, value: bool) -> Result<Self::Value, E> {
                Err(E::custom(format!(
                    r#"freeze_on_demotion is the boolean {value}; it takes "freeze_owner" or "no_effect""#
                )))
            }

            // A JSON object lands here, and so does a non-integer number under arbitrary_precision.
            fn visit_map<A: serde::de::MapAccess<'de>>(
                self,
                _map: A,
            ) -> Result<Self::Value, A::Error> {
                Err(serde::de::Error::custom(
                    r#"freeze_on_demotion is not a string; it takes "freeze_owner" or "no_effect""#,
                ))
            }
        }
        deserializer.deserialize_any(Named)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::{assert_d, d};

    #[test]
    fn deserialize_streamline_config() {
        let json = r#"{
            "volume_to_dollar_multiplier": 1.5,
            "commissionable_depth": 7,
            "dynamic_compression": [
                { "level": 1, "min_rank": "active", "percent": 0.05 },
                { "level": 2, "min_rank": "bronze", "percent": 0.04 },
                { "level": 3, "min_rank": "silver", "percent": 0.03 },
                { "level": 4, "min_rank": "gold", "percent": 0.02 },
                { "level": 5, "min_rank": "platinum", "percent": 0.01 }
            ],
            "streams": {
                "additional_per_rank": {
                    "silver": 1,
                    "gold": 2,
                    "platinum": 4
                },
                "assignment_mode": "round_robin",
                "per_enrollment_choice": true,
                "freeze_on_demotion": "freeze_owner"
            }
        }"#;
        let config: StreamlineCommissionConfig = serde_json::from_str(json).unwrap();
        assert_eq!(config.volume_to_dollar_multiplier, Some(d!(1.5)));
        assert_eq!(config.max_depth, 7);
        assert_eq!(config.levels.len(), 5);
        assert_eq!(config.levels[0].level, 1);
        assert_eq!(config.levels[0].min_rank, "active");
        assert_d!(config.levels[0].percent, 0.05);
        assert_eq!(config.levels[4].level, 5);
        assert_eq!(config.levels[4].min_rank, "platinum");
        assert_d!(config.levels[4].percent, 0.01);

        let stream_cfg = config.stream_config.as_ref().unwrap();
        assert_eq!(stream_cfg.additional_streams.len(), 3);
        assert_eq!(stream_cfg.additional_streams["silver"], 1);
        assert_eq!(stream_cfg.additional_streams["gold"], 2);
        assert_eq!(stream_cfg.additional_streams["platinum"], 4);
        assert!(matches!(
            stream_cfg.assignment_mode,
            StreamAssignmentMode::RoundRobin
        ));
        assert!(stream_cfg.enrollment_stream_choice);
        assert_eq!(stream_cfg.freeze_on_demotion, FreezeOnDemotion::FreezeOwner);
    }

    #[test]
    fn deserialize_streamline_level() {
        let json = r#"{
            "level": 4,
            "min_rank": "gold",
            "percent": 0.03
        }"#;
        let level: StreamlineLevel = serde_json::from_str(json).unwrap();
        assert_eq!(level.level, 4);
        assert_eq!(level.min_rank, "gold");
        assert_d!(level.percent, 0.03);
    }

    #[test]
    fn deserialize_stream_config() {
        let json = r#"{
            "additional_per_rank": {
                "bronze": 1,
                "silver": 2,
                "gold": 3,
                "diamond": 5
            },
            "assignment_mode": "sponsor_stream",
            "per_enrollment_choice": false,
            "freeze_on_demotion": "no_effect"
        }"#;
        let config: StreamConfig = serde_json::from_str(json).unwrap();
        assert_eq!(config.additional_streams.len(), 4);
        assert_eq!(config.additional_streams["bronze"], 1);
        assert_eq!(config.additional_streams["silver"], 2);
        assert_eq!(config.additional_streams["gold"], 3);
        assert_eq!(config.additional_streams["diamond"], 5);
        assert!(matches!(
            config.assignment_mode,
            StreamAssignmentMode::SponsorStream
        ));
        assert!(!config.enrollment_stream_choice);
        assert_eq!(config.freeze_on_demotion, FreezeOnDemotion::NoEffect);
    }

    #[test]
    fn deserialize_stream_assignment_modes() {
        let json_sponsor = r#""sponsor_stream""#;
        let mode: StreamAssignmentMode = serde_json::from_str(json_sponsor).unwrap();
        assert!(matches!(mode, StreamAssignmentMode::SponsorStream));

        let json_robin = r#""round_robin""#;
        let mode: StreamAssignmentMode = serde_json::from_str(json_robin).unwrap();
        assert!(matches!(mode, StreamAssignmentMode::RoundRobin));
    }

    #[test]
    fn deserialize_streamline_minimal() {
        let json = r#"{
            "volume_to_dollar_multiplier": null,
            "commissionable_depth": 5,
            "dynamic_compression": [
                { "level": 1, "min_rank": "active", "percent": 0.10 },
                { "level": 2, "min_rank": "bronze", "percent": 0.05 }
            ],
            "streams": null
        }"#;
        let config: StreamlineCommissionConfig = serde_json::from_str(json).unwrap();
        assert!(config.volume_to_dollar_multiplier.is_none());
        assert_eq!(config.max_depth, 5);
        assert_eq!(config.levels.len(), 2);
        assert_eq!(config.levels[0].level, 1);
        assert_eq!(config.levels[0].min_rank, "active");
        assert_d!(config.levels[0].percent, 0.10);
        assert_eq!(config.levels[1].level, 2);
        assert_eq!(config.levels[1].min_rank, "bronze");
        assert_d!(config.levels[1].percent, 0.05);
        assert!(config.stream_config.is_none());
    }

    #[test]
    fn freeze_on_demotion_reads_its_named_values() {
        let owner: FreezeOnDemotion = serde_json::from_str(r#""freeze_owner""#).unwrap();
        let none: FreezeOnDemotion = serde_json::from_str(r#""no_effect""#).unwrap();
        assert_eq!(owner, FreezeOnDemotion::FreezeOwner);
        assert_eq!(none, FreezeOnDemotion::NoEffect);
        assert_eq!(FreezeOnDemotion::default(), FreezeOnDemotion::FreezeOwner);
    }

    #[test]
    fn freeze_on_demotion_refuses_a_bool() {
        for value in [true, false] {
            let err = serde_json::from_str::<FreezeOnDemotion>(&value.to_string())
                .unwrap_err()
                .to_string();
            assert!(
                err.starts_with(&format!(
                    r#"freeze_on_demotion is the boolean {value}; it takes "freeze_owner" or "no_effect""#
                )),
                "{err}"
            );
        }
    }

    #[test]
    fn a_loaded_plan_names_a_bool_freeze_on_demotion() {
        let json = r#"{
            "config": {
                "id": "5a000000-0000-4000-8000-000000000001",
                "name": "S",
                "streamline_commission": {
                    "volume_to_dollar_multiplier": 1.0,
                    "commissionable_depth": 1,
                    "dynamic_compression": [{ "level": 1, "min_rank": "member", "percent": 0.1 }],
                    "streams": {
                        "additional_per_rank": {},
                        "assignment_mode": "sponsor_stream",
                        "per_enrollment_choice": false,
                        "freeze_on_demotion": true
                    }
                }
            },
            "type": "streamline"
        }"#;
        let err = serde_json::from_str::<crate::config::StructureConfig>(json)
            .unwrap_err()
            .to_string();
        assert!(
            err.contains(
                r#"freeze_on_demotion is the boolean true; it takes "freeze_owner" or "no_effect""#
            ),
            "{err}"
        );
    }

    #[test]
    fn freeze_on_demotion_names_a_number_as_not_a_name() {
        let err = serde_json::from_str::<FreezeOnDemotion>("3")
            .unwrap_err()
            .to_string();
        assert!(
            err.contains(r#"expected freeze_on_demotion as "freeze_owner" or "no_effect""#),
            "{err}"
        );
    }

    #[test]
    fn freeze_on_demotion_names_a_decimal_as_not_a_string() {
        for text in ["1.5", "{}"] {
            let err = serde_json::from_str::<FreezeOnDemotion>(text)
                .unwrap_err()
                .to_string();
            assert!(
                err.starts_with(
                    r#"freeze_on_demotion is not a string; it takes "freeze_owner" or "no_effect""#
                ),
                "{text}: {err}"
            );
        }
    }

    #[test]
    fn freeze_on_demotion_names_an_unknown_value() {
        let err = serde_json::from_str::<FreezeOnDemotion>(r#""freeze""#)
            .unwrap_err()
            .to_string();
        assert!(
            err.starts_with(
                r#"freeze_on_demotion is "freeze"; it takes "freeze_owner" or "no_effect""#
            ),
            "{err}"
        );
    }
}
