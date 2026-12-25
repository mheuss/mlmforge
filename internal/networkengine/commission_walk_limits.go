package networkengine

import (
	"encoding/json"
	"fmt"
)

const (
	// maxWalkSteps is the most walk steps one commission result may carry.
	maxWalkSteps = 600_000
	// maxWalkRecords is the most walk records one commission result may carry.
	maxWalkRecords = 300_000
)

// UnmarshalJSON refuses a result that carries more walks or walk steps than the limits.
func (r *CommissionCalculationResultDTO) UnmarshalJSON(data []byte) error {
	// Counted before the full decode, so a refused result is never built.
	if err := checkWalkLimits(data, maxWalkSteps, maxWalkRecords); err != nil {
		return err
	}
	// A walk that omits its steps would otherwise keep steps the count never saw.
	*r = CommissionCalculationResultDTO{}
	type plain CommissionCalculationResultDTO
	return json.Unmarshal(data, (*plain)(r))
}

// checkWalkLimits counts the walks and walk steps in a commission result.
func checkWalkLimits(data []byte, maxSteps, maxRecords int) error {
	var counted struct {
		Walks []struct {
			Steps []struct{} `json:"steps"`
		} `json:"walks"`
	}
	if err := json.Unmarshal(data, &counted); err != nil {
		return err
	}
	if records := len(counted.Walks); records > maxRecords {
		return fmt.Errorf("walk records reached %d; the limit is %d", records, maxRecords)
	}
	steps := 0
	for _, walk := range counted.Walks {
		steps += len(walk.Steps)
	}
	if steps > maxSteps {
		return fmt.Errorf("walk steps reached %d; the limit is %d", steps, maxSteps)
	}
	return nil
}
