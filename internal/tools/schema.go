package tools

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// JSONSchemaValidator compiles tool parameter schemas with the
// santhosh-tekuri/jsonschema implementation of JSON Schema 2020-12.
type JSONSchemaValidator struct{}

// NewJSONSchemaValidator returns the default schema validator.
func NewJSONSchemaValidator() SchemaValidator { return JSONSchemaValidator{} }

type compiledJSONSchema struct {
	schema *jsonschema.Schema
}

// Compile parses and compiles one schema document. An empty document is
// treated as a permissive object schema so no-argument tools work.
func (JSONSchemaValidator) Compile(schema json.RawMessage) (CompiledSchema, error) {
	if len(bytes.TrimSpace(schema)) == 0 {
		schema = json.RawMessage(`{"type":"object"}`)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
	if err != nil {
		return nil, fmt.Errorf("parse schema: %w", err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	const loc = "tool:///schema.json"
	if err := compiler.AddResource(loc, doc); err != nil {
		return nil, fmt.Errorf("add schema: %w", err)
	}
	compiled, err := compiler.Compile(loc)
	if err != nil {
		return nil, fmt.Errorf("compile schema: %w", err)
	}
	return &compiledJSONSchema{schema: compiled}, nil
}

// Validate validates raw JSON arguments against the compiled schema.
func (c *compiledJSONSchema) Validate(doc json.RawMessage) error {
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(doc))
	if err != nil {
		return fmt.Errorf("parse arguments: %w", err)
	}
	if err := c.schema.Validate(inst); err != nil {
		return fmt.Errorf("schema validation failed: %w", err)
	}
	return nil
}
