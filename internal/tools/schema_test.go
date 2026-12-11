package tools

import (
	"encoding/json"
	"testing"
)

func TestJSONSchemaValidator(t *testing.T) {
	v := NewJSONSchemaValidator()
	compiled, err := v.Compile(json.RawMessage(`{
		"type":"object",
		"properties":{"n":{"type":"integer"},"mode":{"enum":["a","b"]}},
		"required":["n"],
		"additionalProperties":false
	}`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	valid := []string{`{"n":1}`, `{"n":-2,"mode":"a"}`}
	for _, doc := range valid {
		if err := compiled.Validate(json.RawMessage(doc)); err != nil {
			t.Fatalf("Validate(%s) = %v, want nil", doc, err)
		}
	}

	invalid := []string{
		`{}`,
		`{"n":"x"}`,
		`{"n":1.5}`,
		`{"n":1,"mode":"z"}`,
		`{"n":1,"extra":true}`,
		`null`,
		`[]`,
		`not json`,
	}
	for _, doc := range invalid {
		if err := compiled.Validate(json.RawMessage(doc)); err == nil {
			t.Fatalf("Validate(%s) = nil, want error", doc)
		}
	}
}

func TestJSONSchemaValidatorEmptySchemaIsPermissive(t *testing.T) {
	v := NewJSONSchemaValidator()
	compiled, err := v.Compile(nil)
	if err != nil {
		t.Fatalf("Compile(nil): %v", err)
	}
	if err := compiled.Validate(json.RawMessage(`{"anything":true}`)); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestJSONSchemaValidatorRejectsMalformedSchema(t *testing.T) {
	v := NewJSONSchemaValidator()
	if _, err := v.Compile(json.RawMessage(`{"type":`)); err == nil {
		t.Fatal("expected parse error")
	}
	if _, err := v.Compile(json.RawMessage(`{"type": 123}`)); err == nil {
		t.Fatal("expected compile error")
	}
}
