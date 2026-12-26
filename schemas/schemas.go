// Package schemas holds the JSON Schemas of the files that people write.
package schemas

import _ "embed"

// CompensationPlan is the JSON Schema of a compensation plan.
//
//go:embed compensation-plan.schema.json
var CompensationPlan []byte
