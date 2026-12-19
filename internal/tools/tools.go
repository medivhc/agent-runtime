// Package tools defines the tool registry, call protocol and the JSON-schema
// validation seam used by the runtime.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"sync"

	"github.com/medivhc/agent-runtime/internal/cred"
	"github.com/medivhc/agent-runtime/internal/domain"
)

// Registry-level errors. Callers map these to startup failures; per-call
// failures are returned as model-recoverable Result values by Invoke.
var (
	ErrInvalidToolName = errors.New("tools: invalid tool name")
	ErrDuplicateTool   = errors.New("tools: duplicate tool name")
	ErrNilSchema       = errors.New("tools: nil schema validator")
	ErrDenied          = errors.New("tools: denied by policy")
)

// toolNamePattern matches the OpenAI function-name constraint
// (DESIGN §4.4 rule 1).
var toolNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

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
	mu        sync.RWMutex
	validator SchemaValidator
	tools     map[string]Tool
	specs     map[string]domain.ToolSpec
	schemas   map[string]CompiledSchema
}

// NewRegistry builds an empty registry.
func NewRegistry(v SchemaValidator) *Registry {
	return &Registry{
		validator: v,
		tools:     make(map[string]Tool),
		specs:     make(map[string]domain.ToolSpec),
		schemas:   make(map[string]CompiledSchema),
	}
}

// Register adds a tool and compiles its parameter schema.
func (r *Registry) Register(t Tool) error {
	if t == nil {
		return fmt.Errorf("%w: nil tool", ErrInvalidToolName)
	}
	spec := t.Spec()
	if !toolNamePattern.MatchString(spec.Name) {
		return fmt.Errorf("%w: %q", ErrInvalidToolName, spec.Name)
	}
	if r.validator == nil {
		return ErrNilSchema
	}

	params := spec.Parameters
	if len(bytes.TrimSpace(params)) == 0 {
		params = json.RawMessage(`{"type":"object"}`)
	}

	compiled, err := r.validator.Compile(params)
	if err != nil {
		return fmt.Errorf("tools: compile schema for %q: %w", spec.Name, err)
	}
	spec.Parameters = params

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.tools[spec.Name]; exists {
		return fmt.Errorf("%w: %q", ErrDuplicateTool, spec.Name)
	}
	r.tools[spec.Name] = t
	r.specs[spec.Name] = spec
	r.schemas[spec.Name] = compiled
	return nil
}

// Replace atomically removes remove names and adds add tools. Every added tool
// is validated and its schema compiled before any mutation, so invalid schemas,
// duplicate additions, or collisions with tools outside remove leave the
// registry unchanged. Missing remove names are ignored; an added tool may
// reuse a removed name. Callers own the remove list and must not pass names of
// tools they do not manage.
func (r *Registry) Replace(remove []string, add []Tool) error {
	type preparedTool struct {
		tool   Tool
		spec   domain.ToolSpec
		schema CompiledSchema
	}
	prepared := make([]preparedTool, 0, len(add))
	addNames := make(map[string]bool, len(add))
	for _, t := range add {
		if t == nil {
			return fmt.Errorf("%w: nil tool", ErrInvalidToolName)
		}
		spec := t.Spec()
		if !toolNamePattern.MatchString(spec.Name) {
			return fmt.Errorf("%w: %q", ErrInvalidToolName, spec.Name)
		}
		if addNames[spec.Name] {
			return fmt.Errorf("%w: %q", ErrDuplicateTool, spec.Name)
		}
		addNames[spec.Name] = true
		if r.validator == nil {
			return ErrNilSchema
		}
		params := spec.Parameters
		if len(bytes.TrimSpace(params)) == 0 {
			params = json.RawMessage(`{"type":"object"}`)
		}
		compiled, err := r.validator.Compile(params)
		if err != nil {
			return fmt.Errorf("tools: compile schema for %q: %w", spec.Name, err)
		}
		spec.Parameters = params
		prepared = append(prepared, preparedTool{tool: t, spec: spec, schema: compiled})
	}
	removeSet := make(map[string]bool, len(remove))
	for _, name := range remove {
		removeSet[name] = true
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range prepared {
		if _, exists := r.tools[p.spec.Name]; exists && !removeSet[p.spec.Name] {
			return fmt.Errorf("%w: %q", ErrDuplicateTool, p.spec.Name)
		}
	}
	for name := range removeSet {
		delete(r.tools, name)
		delete(r.specs, name)
		delete(r.schemas, name)
	}
	for _, p := range prepared {
		r.tools[p.spec.Name] = p.tool
		r.specs[p.spec.Name] = p.spec
		r.schemas[p.spec.Name] = p.schema
	}
	return nil
}

// Lookup returns a registered tool by name.
func (r *Registry) Lookup(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[name]
	return t, ok
}

// Specs returns the advertised tool schemas. An empty allowed list means all.
// The order is deterministic: sorted by name for "all", otherwise the caller's
// allowlist order with unknown/duplicate names dropped.
func (r *Registry) Specs(allowed []string) []domain.ToolSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if len(allowed) == 0 {
		names := make([]string, 0, len(r.specs))
		for name := range r.specs {
			names = append(names, name)
		}
		sort.Strings(names)
		out := make([]domain.ToolSpec, 0, len(names))
		for _, name := range names {
			out = append(out, cloneSpec(r.specs[name]))
		}
		return out
	}

	seen := make(map[string]struct{}, len(allowed))
	out := make([]domain.ToolSpec, 0, len(allowed))
	for _, name := range allowed {
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		if spec, ok := r.specs[name]; ok {
			out = append(out, cloneSpec(spec))
		}
	}
	return out
}

func cloneSpec(spec domain.ToolSpec) domain.ToolSpec {
	if spec.Parameters != nil {
		spec.Parameters = append(json.RawMessage(nil), spec.Parameters...)
	}
	return spec
}

// decodeArguments unmarshals tool arguments with the shared error prefix used
// by every built-in tool.
func decodeArguments(raw json.RawMessage, dst any) error {
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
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
