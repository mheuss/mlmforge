//! The identity of a structure in a compensation plan.

use std::fmt;

use serde::{Deserialize, Deserializer, Serialize, de};
use uuid::Uuid;

/// Identifies one structure in a compensation plan.
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize)]
#[serde(transparent)]
pub struct PlanStructureId(Uuid);

impl PlanStructureId {
    /// The accepted form, in words an error message can use.
    pub const FORM: &'static str = "a lowercase hyphenated UUID that is not all zeros";

    /// Read an ID, accepting only [`Self::FORM`].
    pub fn parse(text: &str) -> Option<Self> {
        let id = Uuid::try_parse(text).ok()?;
        let canonical = id.to_string() == text;
        (canonical && !id.is_nil()).then_some(Self(id))
    }
}

impl fmt::Display for PlanStructureId {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        self.0.fmt(f)
    }
}

impl<'de> Deserialize<'de> for PlanStructureId {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let text = String::deserialize(deserializer)?;
        Self::parse(&text).ok_or_else(|| {
            de::Error::custom(format!(
                "{text:?} is not a plan structure id; it takes {}",
                Self::FORM
            ))
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const CANONICAL: &str = "5a000000-0000-4000-8000-00000000000b";

    #[test]
    fn an_id_round_trips_as_its_canonical_text() {
        let json = format!("\"{CANONICAL}\"");
        let id: PlanStructureId = serde_json::from_str(&json).unwrap();
        assert_eq!(id.to_string(), CANONICAL);
        assert_eq!(serde_json::to_string(&id).unwrap(), json);
    }

    #[test]
    fn only_the_canonical_form_is_an_id() {
        for text in [
            "5A000000-0000-4000-8000-00000000000B",
            "5a00000000004000800000000000000b",
            "{5a000000-0000-4000-8000-00000000000b}",
            "urn:uuid:5a000000-0000-4000-8000-00000000000b",
            " 5a000000-0000-4000-8000-00000000000b",
            "00000000-0000-0000-0000-000000000000",
            "primary",
            "",
        ] {
            assert_eq!(PlanStructureId::parse(text), None, "{text:?}");
            let refused = serde_json::from_value::<PlanStructureId>(text.into()).unwrap_err();
            assert_eq!(
                refused.to_string(),
                format!(
                    "{text:?} is not a plan structure id; it takes {}",
                    PlanStructureId::FORM
                )
            );
        }
    }
}
