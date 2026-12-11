// Package tools defines the tool registry and the JSON-schema validation seam.
package tools

import (
	"context"
	"encoding/json"

	"github.com/medivhc/agent-runtime/internal/cred"
	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/errs"
)

// Call is one tool invocation prepared by the engine.
type Call struct {
	ID          string
	SessionID   string
	TurnID      string
	Name        string
	Arguments   json.RawMessage
	Workspace   string
	Credentials cred.Grants // zero value means no credential
}

// Result is the value returned to the model.
type Result struct {
	Content    string
	IsError    bool
	Structured json.RawMessage
	Truncated  bool
	Meta       map[string]string
}

// Tool is the contract every built-in tool implements.
type Tool interface {
	Spec() domain.ToolSpec
	Call(ctx context.Context, call Call) (Result, error)
}

// Credentialed is implemented by tools that need configured credentials.
type Credentialed interface {
	RequiredCredentials(call Call) ([]string, error)
}

// Registry holds registered tools and their compiled schemas.
type Registry struct {
	validator SchemaValidator
	tools     map[string]Tool
	schemas   map[string]CompiledSchema
}

// NewRegistry builds an empty registry.
func NewRegistry(v SchemaValidator) *Registry {
	return &Registry{
		validator: v,
		tools:     make(map[string]Tool),
		schemas:   make(map[string]CompiledSchema),
	}
}

// Register adds a tool and compiles its parameter schema.
func (r *Registry) Register(t Tool) error {
	return errs.ErrNotImplemented
}

// Lookup returns a registered tool by name.
func (r *Registry) Lookup(name string) (Tool, bool) {
	return nil, false
}

// Specs returns the advertised tool schemas. An empty allowed list means all.
func (r *Registry) Specs(allowed []string) []domain.ToolSpec {
	return nil
}

// SchemaValidator compiles JSON Schema documents.
type SchemaValidator interface {
	Compile(schema json.RawMessage) (CompiledSchema, error)
}

// CompiledSchema validates one JSON document.
type CompiledSchema interface {
	Validate(doc json.RawMessage) error
}
