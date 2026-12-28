//! Serde helpers shared by the plan config types and the worker's request
//! params.

use crate::decimal::AuthoredDec;
use std::collections::{BTreeMap, HashMap};
use uuid::Uuid;

/// Deserializes a value, reading an explicit JSON `null` as `T::default()`.
///
/// A nil Go slice or map marshals to JSON `null`, not `[]` or `{}`.
/// `#[serde(default)]` covers an *absent* key; it does not cover a key present
/// with a null value. So a caller that leaves a collection unset sends the one
/// shape neither plain serde path accepts.
///
/// Pair it with the field's requiredness:
///
/// | The field is | Attribute | Absent | Null |
/// |---|---|---|---|
/// | Required | `#[serde(deserialize_with = "null_as_empty")]` | error | empty |
/// | Optional | `#[serde(default, deserialize_with = "null_as_empty")]` | empty | empty |
///
/// Do **not** reach for Go's `omitempty` on a required field. On its own it
/// breaks the call: when the collection is empty the key vanishes, this
/// attribute has no `default` to fall back on, and the caller gets
/// `INVALID_PARAMS`. The real trap is what comes next — add `default` to make it
/// work again and a dropped field becomes indistinguishable from an empty one,
/// which on a money path pays zero instead of complaining. Keep required fields
/// null-tolerant and nothing more.
///
/// This widens null to `T::default()` for any `T: Default`. On a collection
/// that reads as "empty", which is what it is for. On a numeric field it would
/// silently produce `0` — the name is chosen so that misuse reads wrong at the
/// call site.
pub fn null_as_empty<'de, D, T>(deserializer: D) -> Result<T, D::Error>
where
    D: serde::Deserializer<'de>,
    T: Default + serde::Deserialize<'de>,
{
    let opt = <Option<T> as serde::Deserialize>::deserialize(deserializer)?;
    Ok(opt.unwrap_or_default())
}

/// Deserializes a map keyed by UUID strings, refusing two keys that name one UUID.
///
/// Two keys name one UUID when they repeat, `{"a…": 1, "a…": 2}`, or when they
/// spell it differently, `"aaaaaaaa-…"` and `"AAAAAAAA-…"`. It reads
/// each entry in turn and refuses the second.
///
/// A JSON `null` reads as an empty map. Pair it with no `default`, so an absent
/// field is still refused. Pair it with `default` for an optional field.
pub fn null_as_empty_unique_uuid_keys<'de, D, V>(
    deserializer: D,
) -> Result<HashMap<Uuid, V>, D::Error>
where
    D: serde::Deserializer<'de>,
    V: serde::Deserialize<'de>,
{
    Ok(optional_unique_uuid_keys(deserializer)?.unwrap_or_default())
}

/// Deserializes an optional map keyed by UUID strings, refusing two keys that name one UUID.
///
/// A JSON `null` reads as `None`. A map reads as `Some`, even when it is empty.
/// Pair it with `default`, so an absent field is also `None`.
pub fn optional_unique_uuid_keys<'de, D, V>(
    deserializer: D,
) -> Result<Option<HashMap<Uuid, V>>, D::Error>
where
    D: serde::Deserializer<'de>,
    V: serde::Deserialize<'de>,
{
    struct Entries<V>(std::marker::PhantomData<V>);

    impl<'de, V: serde::Deserialize<'de>> serde::de::Visitor<'de> for Entries<V> {
        type Value = Option<HashMap<Uuid, V>>;

        fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
            f.write_str("null or a map keyed by UUID")
        }

        fn visit_none<E: serde::de::Error>(self) -> Result<Self::Value, E> {
            Ok(None)
        }

        fn visit_unit<E: serde::de::Error>(self) -> Result<Self::Value, E> {
            Ok(None)
        }

        fn visit_some<D2: serde::Deserializer<'de>>(
            self,
            deserializer: D2,
        ) -> Result<Self::Value, D2::Error> {
            deserializer
                .deserialize_map(UniqueKeys(std::marker::PhantomData))
                .map(Some)
        }
    }

    deserializer.deserialize_option(Entries(std::marker::PhantomData))
}

/// Reads a map keyed by UUID strings and refuses the second key that names a UUID.
struct UniqueKeys<V>(std::marker::PhantomData<V>);

impl<'de, V: serde::Deserialize<'de>> serde::de::Visitor<'de> for UniqueKeys<V> {
    type Value = HashMap<Uuid, V>;

    fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("null or a map keyed by UUID")
    }

    fn visit_map<A: serde::de::MapAccess<'de>>(self, mut map: A) -> Result<Self::Value, A::Error> {
        let mut out = HashMap::new();
        while let Some(key) = map.next_key::<String>()? {
            let id = Uuid::parse_str(&key)
                .map_err(|e| serde::de::Error::custom(format!("key {key:?} is not a UUID: {e}")))?;
            let value = map.next_value::<V>()?;
            if out.insert(id, value).is_some() {
                return Err(serde::de::Error::custom(format!(
                    "{id} is named by two keys"
                )));
            }
        }
        Ok(out)
    }
}

/// Parses JSON string map keys into `u8`, rejecting two spellings of one key.
///
/// The accepted spelling has to match the other two layers exactly, in both
/// directions. The schema's `propertyNames` patterns are `^0*(...)` and Go's
/// `validateU8MapKeys` (`internal/config/rules.go`) uses
/// `strconv.ParseUint(key, 10, 8)`. Both accept leading zeros and both reject a
/// sign, so this does the same.
///
/// `str::parse::<u8>` on its own is not that: it accepts `"+5"`, which the other
/// two refuse. Matching them cannot be left to the upstream gate, because the
/// engine deliberately does not trust that the gate ran — that distrust is why
/// `handle_load_plan` validates at all (HEU-517). Digits are checked here
/// instead.
///
/// What it will not accept is `"1"` and `"01"` in the same map. Those name one
/// entry, one value silently wins, and on a money path that is a wrong payout.
/// No caller can have meant it, so it is an error rather than a policy.
///
/// This does not cover a literally repeated key, `{"1": 0.05, "1": 0.09}`.
/// Serde's map visitor collapses that to the last value before this function
/// sees it, so the collision is already gone. Go's `encoding/json` does the
/// same, so both sides agree — but do not read the check below as covering it.
fn parse_u8_keys<E>(raw: BTreeMap<String, AuthoredDec>) -> Result<BTreeMap<u8, AuthoredDec>, E>
where
    E: serde::de::Error,
{
    let mut out = BTreeMap::new();
    for (k, v) in raw {
        // `parse::<u8>` would accept "+5"; the schema pattern and
        // `strconv.ParseUint` both refuse a sign. Check before parsing so all
        // three layers accept the same set.
        if k.is_empty() || !k.bytes().all(|b| b.is_ascii_digit()) {
            return Err(E::custom(format!(
                "invalid integer key '{k}': expected decimal digits only"
            )));
        }
        let key = k
            .parse::<u8>()
            .map_err(|e| E::custom(format!("invalid integer key '{k}': {e}")))?;
        if out.insert(key, v).is_some() {
            return Err(E::custom(format!(
                "duplicate integer key {key}: the map spells it more than one way"
            )));
        }
    }
    Ok(out)
}

/// Deserializes a `BTreeMap<u8, AuthoredDec>` from JSON string keys.
///
/// JSON object keys are always strings. Reading them into `BTreeMap<u8, _>`
/// directly works only on `serde_json`'s native path, which coerces string keys
/// to integers. Serde's `Content` buffer, used whenever an adjacently- or
/// internally-tagged enum meets its content before its tag, does not coerce.
/// Reading into `BTreeMap<String, _>` first sidesteps the coercion path
/// entirely, so both routes parse the same JSON.
///
/// See `config/mod.rs` on `StructureConfig` for why the buffer gets used, and
/// UC-NET-007 in `docs/use-cases/network-engine.md`.
pub(crate) fn u8_keyed_map<'de, D>(deserializer: D) -> Result<BTreeMap<u8, AuthoredDec>, D::Error>
where
    D: serde::Deserializer<'de>,
{
    let string_keyed =
        <BTreeMap<String, AuthoredDec> as serde::Deserialize>::deserialize(deserializer)?;
    parse_u8_keys::<D::Error>(string_keyed)
}

/// Deserializes a rank-keyed table of `u8`-keyed rate maps.
///
/// Same reasoning as [`u8_keyed_map`]. The outer keys are rank names and stay
/// strings; only the inner keys are parsed. This cannot delegate to
/// [`u8_keyed_map`] through `deserialize_with`, because that attribute applies
/// at the outer field.
pub(crate) fn rank_keyed_u8_map<'de, D>(
    deserializer: D,
) -> Result<BTreeMap<String, BTreeMap<u8, AuthoredDec>>, D::Error>
where
    D: serde::Deserializer<'de>,
{
    let raw = <BTreeMap<String, BTreeMap<String, AuthoredDec>> as serde::Deserialize>::deserialize(
        deserializer,
    )?;
    raw.into_iter()
        .map(|(rank, rates)| parse_u8_keys::<D::Error>(rates).map(|parsed| (rank, parsed)))
        .collect()
}

/// Deserializes an optional `BTreeMap<u8, AuthoredDec>` from JSON string keys.
///
/// Same reasoning as [`u8_keyed_map`]. Pair it with `#[serde(default)]` at the
/// call site: `deserialize_with` disables serde's built-in "absent `Option` is
/// `None`" handling, and without `default` the field silently becomes required.
pub(crate) fn optional_u8_keyed_map<'de, D>(
    deserializer: D,
) -> Result<Option<BTreeMap<u8, AuthoredDec>>, D::Error>
where
    D: serde::Deserializer<'de>,
{
    let raw =
        <Option<BTreeMap<String, AuthoredDec>> as serde::Deserialize>::deserialize(deserializer)?;
    raw.map(parse_u8_keys::<D::Error>).transpose()
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::assert_d;
    use serde::Deserialize;

    // `Debug` is required: `unwrap_err()` formats the success type.
    #[derive(Debug, Deserialize)]
    struct Flat {
        #[serde(deserialize_with = "u8_keyed_map")]
        rates: BTreeMap<u8, AuthoredDec>,
    }

    #[derive(Debug, Deserialize)]
    struct Nested {
        #[serde(deserialize_with = "rank_keyed_u8_map")]
        table: BTreeMap<String, BTreeMap<u8, AuthoredDec>>,
    }

    // `default` is mandatory alongside `deserialize_with` on an Option field.
    // Serde reads a bare `Option<T>` as `None` when absent; adding
    // `deserialize_with` disables that and makes the field required.
    #[derive(Debug, Deserialize)]
    struct Optional {
        #[serde(default, deserialize_with = "optional_u8_keyed_map")]
        rates: Option<BTreeMap<u8, AuthoredDec>>,
    }

    #[test]
    fn flat_map_parses_string_keys() {
        let v: Flat = serde_json::from_str(r#"{"rates":{"1":0.05,"255":0.01}}"#).unwrap();
        assert_d!(v.rates[&1], 0.05);
        assert_d!(v.rates[&255], 0.01);
    }

    #[test]
    fn flat_map_accepts_empty() {
        let v: Flat = serde_json::from_str(r#"{"rates":{}}"#).unwrap();
        assert!(v.rates.is_empty());
    }

    #[test]
    fn flat_map_rejects_out_of_range_key() {
        let e = serde_json::from_str::<Flat>(r#"{"rates":{"256":0.05}}"#).unwrap_err();
        assert!(e.to_string().contains("256"), "got: {e}");
    }

    #[test]
    fn flat_map_rejects_nonnumeric_key() {
        assert!(serde_json::from_str::<Flat>(r#"{"rates":{"gold":0.05}}"#).is_err());
    }

    /// The schema pattern and Go's `strconv.ParseUint` both refuse a sign, and
    /// `parse::<u8>` alone would accept `"+5"`. The engine cannot defer this to
    /// the upstream gate: it validates precisely because it does not trust that
    /// the gate ran.
    #[test]
    fn flat_map_rejects_signed_and_empty_keys() {
        for key in ["+5", "", " 5", "5 "] {
            let json = format!(r#"{{"rates":{{"{key}":0.05}}}}"#);
            assert!(
                serde_json::from_str::<Flat>(&json).is_err(),
                "key {key:?} should be rejected, Go and the schema both refuse it"
            );
        }
    }

    /// Leading zeros are accepted, matching the schema's `^0*(...)`
    /// `propertyNames` patterns and Go's `strconv.ParseUint` in
    /// `validateU8MapKeys`. Rejecting them in Rust alone would make the worker
    /// refuse plans the validated Go pipeline accepts.
    #[test]
    fn flat_map_accepts_leading_zeros() {
        let v: Flat = serde_json::from_str(r#"{"rates":{"01":0.05}}"#).unwrap();
        assert_d!(v.rates[&1], 0.05);
    }

    /// Two spellings of one key is the case worth rejecting. Silently keeping
    /// one of them is a wrong payout on a money path, and no caller can have
    /// meant it.
    #[test]
    fn flat_map_rejects_duplicate_parsed_keys() {
        let e = serde_json::from_str::<Flat>(r#"{"rates":{"1":0.05,"01":0.09}}"#).unwrap_err();
        assert!(e.to_string().contains("duplicate"), "got: {e}");
    }

    /// Assert on the message, not just `is_err()`. A bare `is_err()` would also
    /// pass if the helper had rejected `"02"` outright as a bad key, which is
    /// exactly the wrong behavior the Go/schema parity constraint rules out.
    #[test]
    fn nested_map_rejects_duplicate_parsed_inner_keys() {
        let json = r#"{"table":{"silver":{"2":0.05,"02":0.09}}}"#;
        let e = serde_json::from_str::<Nested>(json).unwrap_err();
        assert!(e.to_string().contains("duplicate"), "got: {e}");
    }

    /// The permissiveness guarantee has to hold on the nested path too, not
    /// only the flat one.
    #[test]
    fn nested_map_accepts_leading_zeros() {
        let v: Nested = serde_json::from_str(r#"{"table":{"silver":{"03":0.05}}}"#).unwrap();
        assert_d!(v.table["silver"][&3], 0.05);
    }

    #[test]
    fn flat_map_accepts_zero_key() {
        let v: Flat = serde_json::from_str(r#"{"rates":{"0":0.05}}"#).unwrap();
        assert_d!(v.rates[&0], 0.05);
    }

    #[test]
    fn nested_map_parses_inner_keys() {
        let v: Nested =
            serde_json::from_str(r#"{"table":{"silver":{"3":0.05},"gold":{"1":0.1}}}"#).unwrap();
        assert_d!(v.table["silver"][&3], 0.05);
        assert_d!(v.table["gold"][&1], 0.1);
    }

    #[test]
    fn nested_map_accepts_empty_outer_and_inner() {
        let v: Nested = serde_json::from_str(r#"{"table":{}}"#).unwrap();
        assert!(v.table.is_empty());

        let v: Nested = serde_json::from_str(r#"{"table":{"silver":{}}}"#).unwrap();
        assert!(v.table["silver"].is_empty());
    }

    #[test]
    fn optional_map_reads_null_as_none() {
        let v: Optional = serde_json::from_str(r#"{"rates":null}"#).unwrap();
        assert!(v.rates.is_none());
    }

    #[test]
    fn optional_map_reads_empty_object_as_some_empty() {
        let v: Optional = serde_json::from_str(r#"{"rates":{}}"#).unwrap();
        assert_eq!(v.rates, Some(BTreeMap::new()));
    }

    /// Absent must stay `None`. A bare `Option<T>` already behaves that way, so
    /// losing it would be a silent breaking change to `InfinityBonusConfig`,
    /// which the schema does not mark required.
    #[test]
    fn optional_map_reads_absent_as_none() {
        let v: Optional = serde_json::from_str(r#"{}"#).unwrap();
        assert!(v.rates.is_none());
    }

    #[test]
    fn optional_map_parses_string_keys() {
        let v: Optional = serde_json::from_str(r#"{"rates":{"2":0.03}}"#).unwrap();
        assert_d!(v.rates.unwrap()[&2], 0.03);
    }

    #[derive(Debug, Deserialize)]
    struct UuidKeyed {
        #[serde(deserialize_with = "null_as_empty_unique_uuid_keys")]
        map: HashMap<Uuid, u32>,
    }

    const LOWER: &str = "aaaaaaaa-0000-4000-8000-00000000000a";
    const UPPER: &str = "AAAAAAAA-0000-4000-8000-00000000000A";

    #[test]
    fn unique_uuid_keys_refuses_two_spellings_of_one_uuid_in_either_order() {
        for text in [
            format!(r#"{{"map":{{"{LOWER}":1,"{UPPER}":2}}}}"#),
            format!(r#"{{"map":{{"{UPPER}":2,"{LOWER}":1}}}}"#),
        ] {
            let err = serde_json::from_str::<UuidKeyed>(&text)
                .unwrap_err()
                .to_string();
            assert!(
                err.contains(&format!("{LOWER} is named by two keys")),
                "{err}"
            );
        }
    }

    /// A repeated key could hide one entry's value.
    #[test]
    fn unique_uuid_keys_refuses_a_repeated_key_in_either_order() {
        for text in [
            format!(r#"{{"map":{{"{LOWER}":1,"{LOWER}":2}}}}"#),
            format!(r#"{{"map":{{"{LOWER}":2,"{LOWER}":1}}}}"#),
        ] {
            let err = serde_json::from_str::<UuidKeyed>(&text)
                .unwrap_err()
                .to_string();
            assert!(
                err.contains(&format!("{LOWER} is named by two keys")),
                "{err}"
            );
        }
    }

    #[test]
    fn unique_uuid_keys_keeps_distinct_uuids() {
        let text = format!(r#"{{"map":{{"{UPPER}":1,"aaaaaaaa-0000-4000-8000-00000000000b":2}}}}"#);
        let parsed: UuidKeyed = serde_json::from_str(&text).unwrap();
        assert_eq!(parsed.map.len(), 2);
        assert_eq!(parsed.map[&Uuid::parse_str(LOWER).unwrap()], 1);
    }

    #[test]
    fn unique_uuid_keys_reads_null_as_empty_and_refuses_absent() {
        let parsed: UuidKeyed = serde_json::from_str(r#"{"map":null}"#).unwrap();
        assert!(parsed.map.is_empty());
        let err = serde_json::from_str::<UuidKeyed>("{}")
            .unwrap_err()
            .to_string();
        assert!(err.contains("missing field `map`"), "{err}");
    }

    #[test]
    fn unique_uuid_keys_refuses_a_key_that_is_not_a_uuid() {
        let err = serde_json::from_str::<UuidKeyed>(r#"{"map":{"nope":1}}"#)
            .unwrap_err()
            .to_string();
        assert!(err.contains(r#"key "nope" is not a UUID"#), "{err}");
    }

    #[derive(Debug, Deserialize)]
    struct OptionalUuidKeyed {
        #[serde(default, deserialize_with = "optional_unique_uuid_keys")]
        map: Option<HashMap<Uuid, u32>>,
    }

    #[test]
    fn optional_unique_uuid_keys_reads_absent_and_null_as_none() {
        for text in ["{}", r#"{"map":null}"#] {
            let parsed: OptionalUuidKeyed = serde_json::from_str(text).unwrap();
            assert!(parsed.map.is_none(), "{text}");
        }
    }

    #[test]
    fn optional_unique_uuid_keys_reads_an_empty_map_as_some() {
        let parsed: OptionalUuidKeyed = serde_json::from_str(r#"{"map":{}}"#).unwrap();
        assert_eq!(parsed.map, Some(HashMap::new()));
    }

    #[test]
    fn optional_unique_uuid_keys_refuses_two_spellings_in_either_order() {
        for text in [
            format!(r#"{{"map":{{"{LOWER}":1,"{UPPER}":2}}}}"#),
            format!(r#"{{"map":{{"{UPPER}":2,"{LOWER}":1}}}}"#),
        ] {
            let err = serde_json::from_str::<OptionalUuidKeyed>(&text)
                .unwrap_err()
                .to_string();
            assert!(
                err.contains(&format!("{LOWER} is named by two keys")),
                "{err}"
            );
        }
    }

    #[test]
    fn optional_unique_uuid_keys_keeps_distinct_uuids() {
        let text = format!(r#"{{"map":{{"{UPPER}":1,"aaaaaaaa-0000-4000-8000-00000000000b":2}}}}"#);
        let parsed: OptionalUuidKeyed = serde_json::from_str(&text).unwrap();
        let map = parsed.map.unwrap();
        assert_eq!(map.len(), 2);
        assert_eq!(map[&Uuid::parse_str(LOWER).unwrap()], 1);
    }

    #[test]
    fn optional_unique_uuid_keys_refuses_a_repeated_key() {
        let text = format!(r#"{{"map":{{"{LOWER}":1,"{LOWER}":2}}}}"#);
        let err = serde_json::from_str::<OptionalUuidKeyed>(&text)
            .unwrap_err()
            .to_string();
        assert!(
            err.contains(&format!("{LOWER} is named by two keys")),
            "{err}"
        );
    }

    #[test]
    fn optional_unique_uuid_keys_refuses_a_key_that_is_not_a_uuid() {
        let err = serde_json::from_str::<OptionalUuidKeyed>(r#"{"map":{"nope":1}}"#)
            .unwrap_err()
            .to_string();
        assert!(err.contains(r#"key "nope" is not a UUID"#), "{err}");
    }

    #[test]
    fn both_uuid_helpers_name_the_expected_type_on_a_wrong_type() {
        let required = serde_json::from_str::<UuidKeyed>(r#"{"map":[1]}"#)
            .unwrap_err()
            .to_string();
        let optional = serde_json::from_str::<OptionalUuidKeyed>(r#"{"map":[1]}"#)
            .unwrap_err()
            .to_string();
        for err in [required, optional] {
            assert!(
                err.contains("expected null or a map keyed by UUID"),
                "{err}"
            );
        }
    }
}
