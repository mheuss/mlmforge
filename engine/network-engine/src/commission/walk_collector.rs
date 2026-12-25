//! Holds the walks of one commission result to a size limit.

use std::ops::Deref;

use super::types::{CalculationError, Walk, WalkStep};

/// Most walk steps one commission result carries.
pub(crate) const MAX_WALK_STEPS: usize = 600_000;

/// Most walk records one commission result carries.
pub(crate) const MAX_WALK_RECORDS: usize = 300_000;

/// The walks recorded so far for one commission result.
#[derive(Debug)]
pub(crate) struct WalkCollector {
    walks: Vec<Walk>,
    /// Steps held by `walks`. A walk still being recorded is not in it.
    steps: usize,
    max_steps: usize,
    max_records: usize,
}

impl WalkCollector {
    /// A collector for the walks a result returns.
    pub(crate) fn new() -> Self {
        Self::with_limits(MAX_WALK_STEPS, MAX_WALK_RECORDS)
    }

    /// A collector for walks no result returns.
    pub(crate) fn discarding() -> Self {
        Self::with_limits(usize::MAX, usize::MAX)
    }

    pub(crate) fn with_limits(max_steps: usize, max_records: usize) -> Self {
        Self {
            walks: Vec::new(),
            steps: 0,
            max_steps,
            max_records,
        }
    }

    /// Adds a step to a walk still being recorded, or refuses it.
    pub(crate) fn push_step(
        &self,
        steps: &mut Vec<WalkStep>,
        step: WalkStep,
    ) -> Result<(), CalculationError> {
        let reached = self.steps + steps.len() + 1;
        if reached > self.max_steps {
            return Err(CalculationError::TooManyWalkSteps {
                reached,
                limit: self.max_steps,
            });
        }
        steps.push(step);
        Ok(())
    }

    /// Adds a finished walk, or refuses it.
    pub(crate) fn push(&mut self, walk: Walk) -> Result<(), CalculationError> {
        let reached = self.walks.len() + 1;
        if reached > self.max_records {
            return Err(CalculationError::TooManyWalkRecords {
                reached,
                limit: self.max_records,
            });
        }
        let steps = self.steps + walk.steps.len();
        if steps > self.max_steps {
            return Err(CalculationError::TooManyWalkSteps {
                reached: steps,
                limit: self.max_steps,
            });
        }
        self.steps = steps;
        self.walks.push(walk);
        Ok(())
    }

    /// Sets the stream on every walk from `first` on.
    pub(crate) fn stamp_stream(&mut self, first: usize, stream_id: u32) {
        for walk in &mut self.walks[first..] {
            walk.stream_id = Some(stream_id);
        }
    }

    /// Sets the rank on every walk from `first` on.
    pub(crate) fn stamp_rank(&mut self, first: usize, rank: &str) {
        for walk in &mut self.walks[first..] {
            walk.rank = Some(rank.to_string());
        }
    }

    pub(crate) fn into_walks(self) -> Vec<Walk> {
        self.walks
    }
}

impl Deref for WalkCollector {
    type Target = [Walk];

    fn deref(&self) -> &[Walk] {
        &self.walks
    }
}

#[cfg(test)]
mod tests {
    use uuid::Uuid;

    use super::*;
    use crate::commission::types::{StepOutcome, WalkKind, WalkStop};
    use crate::tree::test_helpers::test_uuid;

    fn step(node_id: Uuid) -> WalkStep {
        WalkStep {
            node_id,
            outcome: StepOutcome::Paid,
            consumed: true,
            earner_rank: None,
        }
    }

    fn walk(index: u32, steps: Vec<WalkStep>) -> Walk {
        Walk {
            index,
            source_id: test_uuid(1),
            kind: WalkKind::Level,
            stream_id: None,
            rank: None,
            steps,
            stop: WalkStop::RootReached,
            stopped_at: None,
        }
    }

    /// Records one walk of `count` steps.
    fn record(walks: &mut WalkCollector, count: usize) -> Result<(), CalculationError> {
        let mut steps = Vec::new();
        for _ in 0..count {
            walks.push_step(&mut steps, step(test_uuid(2)))?;
        }
        walks.push(walk(walks.len() as u32, steps))
    }

    #[test]
    fn steps_are_counted_across_every_walk() {
        let mut walks = WalkCollector::with_limits(5, 10);
        record(&mut walks, 2).unwrap();
        record(&mut walks, 3).unwrap();
        assert_eq!(walks.len(), 2);

        assert_eq!(
            record(&mut walks, 1),
            Err(CalculationError::TooManyWalkSteps {
                reached: 6,
                limit: 5
            })
        );
    }

    #[test]
    fn a_step_over_the_limit_is_refused_before_the_walk_is_finished() {
        let mut walks = WalkCollector::with_limits(5, 10);
        record(&mut walks, 3).unwrap();

        let mut steps = vec![step(test_uuid(2)); 2];
        assert_eq!(
            walks.push_step(&mut steps, step(test_uuid(2))),
            Err(CalculationError::TooManyWalkSteps {
                reached: 6,
                limit: 5
            })
        );
        assert_eq!(steps.len(), 2);
    }

    #[test]
    fn a_walk_with_no_steps_counts_as_a_record() {
        let mut walks = WalkCollector::with_limits(5, 2);
        record(&mut walks, 0).unwrap();
        record(&mut walks, 0).unwrap();

        assert_eq!(
            record(&mut walks, 0),
            Err(CalculationError::TooManyWalkRecords {
                reached: 3,
                limit: 2
            })
        );
    }

    #[test]
    fn a_finished_walk_over_the_step_limit_is_refused_and_not_kept() {
        let mut walks = WalkCollector::with_limits(5, 10);
        record(&mut walks, 3).unwrap();

        assert_eq!(
            walks.push(walk(1, vec![step(test_uuid(2)); 3])),
            Err(CalculationError::TooManyWalkSteps {
                reached: 6,
                limit: 5
            })
        );
        assert_eq!(walks.len(), 1);
        record(&mut walks, 2).unwrap();
    }

    #[test]
    fn each_refusal_gives_the_count_and_the_limit() {
        assert_eq!(
            CalculationError::TooManyWalkSteps {
                reached: 600_001,
                limit: 600_000
            }
            .to_string(),
            "walk steps reached 600001; the limit is 600000"
        );
        assert_eq!(
            CalculationError::TooManyWalkRecords {
                reached: 300_001,
                limit: 300_000
            }
            .to_string(),
            "walk records reached 300001; the limit is 300000"
        );
    }

    #[test]
    fn the_limits_match_the_shared_fixture() {
        let limits: serde_json::Value = serde_json::from_str(include_str!(
            "../../../testdata/contracts/lists/commission_walk_limits.json"
        ))
        .unwrap();

        assert_eq!(
            limits,
            serde_json::json!({
                "max_walk_records_per_response": MAX_WALK_RECORDS,
                "max_walk_steps_per_response": MAX_WALK_STEPS,
            })
        );
    }
}
