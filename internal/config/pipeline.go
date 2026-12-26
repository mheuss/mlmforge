package config

import (
	"fmt"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

// Pipeline validates compensation plan YAML and translates to Rust-ready JSON.
type Pipeline struct {
	schema *jsonschema.Schema
}

// NewPipeline loads and compiles the JSON Schema from the given file path.
// The path can be absolute or relative. The schema must be a valid JSON Schema
// Draft 2020-12 document.
func NewPipeline(schemaPath string) (*Pipeline, error) {
	c := jsonschema.NewCompiler()
	sch, err := c.Compile(schemaPath)
	if err != nil {
		return nil, err
	}
	return &Pipeline{schema: sch}, nil
}

// LoadAndValidate runs the full validation pipeline on compensation plan YAML.
//
// Returns:
//   - jsonBytes: Rust-ready JSON. Non-nil only when no hard errors exist.
//   - errs: Validation errors and warnings. Empty slice on success.
//   - err: Infrastructure failure (schema load error, unexpected internal error).
//
// The pipeline has five steps:
//  1. Schema validation (JSON Schema Draft 2020-12)
//  2. YAML unmarshal to Go structs
//  3. Commission resolution (type-specific second pass)
//  4. Business-rule validation (cross-field, referential integrity)
//  5. Structural translation (YAML-shape to Rust-shape JSON)
//
// Schema errors block all subsequent steps. Business-rule errors block
// translation. Warnings (severity "warning") do not block.
//
// Note: YAML parse errors are returned differently depending on where they occur.
// Step 1 (schema validation) returns parse failures as ValidationError entries.
// Step 2 (struct unmarshal) returns parse failures as the error return value.
// In practice, the same bytes parse successfully in both steps, so step 2 parse
// failures should not occur if step 1 passes.
func (p *Pipeline) LoadAndValidate(yamlBytes []byte) ([]byte, []ValidationError, error) {
	plan, errs, err := p.Load(yamlBytes)
	if err != nil || plan == nil {
		return nil, errs, err
	}
	jsonBytes, err := translateToEngine(plan)
	if err != nil {
		return nil, nil, fmt.Errorf("translation: %w", err)
	}
	return jsonBytes, errs, nil
}

// Load validates compensation plan YAML and returns the plan.
// The plan is nil when errs holds a hard error.
func (p *Pipeline) Load(yamlBytes []byte) (*CompensationPlan, []ValidationError, error) {
	schemaErrs := p.validateSchema(yamlBytes)
	if hasErrors(schemaErrs) {
		return nil, schemaErrs, nil
	}

	var plan CompensationPlan
	if err := yaml.Unmarshal(yamlBytes, &plan); err != nil {
		return nil, nil, fmt.Errorf("yaml unmarshal: %w", err)
	}
	if err := resolveCommissions(&plan); err != nil {
		return nil, nil, fmt.Errorf("commission resolution: %w", err)
	}

	var allErrs []ValidationError
	allErrs = append(allErrs, schemaErrs...) // carry forward any schema warnings
	allErrs = append(allErrs, validateBusinessRules(&plan)...)
	if hasErrors(allErrs) {
		return nil, allErrs, nil
	}
	return &plan, allErrs, nil
}

// hasErrors returns true if any ValidationError has severity "error".
func hasErrors(errs []ValidationError) bool {
	for _, e := range errs {
		if e.Severity == SeverityError {
			return true
		}
	}
	return false
}
