package google

import (
	"reflect"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/types"
)

// genai.Schema has no form for a property without a type or an object without
// properties, so such a schema goes out as standard JSON Schema.
func TestOpenSchemaIsSentAsJSONSchema(t *testing.T) {
	open := types.ParameterSchema{Type: "object", Required: []string{"labels"}, Properties: map[string]types.PropertyDef{
		"labels": {Type: "object"},
		"extra":  {},
	}}
	want := map[string]any{"type": "object", "required": []string{"labels"}, "properties": map[string]any{
		"labels": map[string]any{"type": "object"},
		"extra":  map[string]any{},
	}}
	described := types.ParameterSchema{Type: "object", Properties: map[string]types.PropertyDef{"name": {Type: "string"}}}

	declarations := toGeminiTools([]types.ToolDef{{Name: "open", Parameters: open}, {Name: "described", Parameters: described}})[0].FunctionDeclarations
	if got := declarations[0]; got.Parameters != nil || !reflect.DeepEqual(got.ParametersJsonSchema, any(want)) {
		t.Errorf("open tool: parameters = %v, JSON schema = %v, want only %v", got.Parameters, got.ParametersJsonSchema, want)
	}
	if got := declarations[1]; got.Parameters == nil || got.ParametersJsonSchema != nil {
		t.Errorf("described tool: parameters = %v, JSON schema = %v, want only the first", got.Parameters, got.ParametersJsonSchema)
	}

	a := testAdapter(t, false, "gemini-3.1-flash-lite", nil)
	for _, tt := range []struct {
		schema types.ParameterSchema
		open   bool
	}{{open, true}, {described, false}} {
		_, config, err := a.batchRequest(types.BatchRequest{CustomID: "a", Schema: &tt.schema,
			Messages: types.ForModel([]types.Message{types.UserMsg(types.Text("x"))})})
		if err != nil {
			t.Fatal(err)
		}
		if (config.ResponseJsonSchema != nil) != tt.open || (config.ResponseSchema != nil) == tt.open {
			t.Errorf("open = %v: response schema = %v, JSON schema = %v", tt.open, config.ResponseSchema, config.ResponseJsonSchema)
		}
	}
}
