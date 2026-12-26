package config

import (
	"bytes"
	"fmt"

	"github.com/mlmforge/mlmforge/schemas"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// NewEmbeddedPipeline returns a pipeline that checks plans against the schema
// built into the binary.
func NewEmbeddedPipeline() (*Pipeline, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemas.CompensationPlan))
	if err != nil {
		return nil, fmt.Errorf("read the built-in plan schema: %w", err)
	}
	// A relative name would be resolved against the working directory.
	const name = "https://mlmforge.dev/schemas/compensation-plan.schema.json"
	c := jsonschema.NewCompiler()
	if err := c.AddResource(name, doc); err != nil {
		return nil, fmt.Errorf("add the built-in plan schema: %w", err)
	}
	schema, err := c.Compile(name)
	if err != nil {
		return nil, fmt.Errorf("compile the built-in plan schema: %w", err)
	}
	return &Pipeline{schema: schema}, nil
}
