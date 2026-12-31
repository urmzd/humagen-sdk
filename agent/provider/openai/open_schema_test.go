package openai

import (
	"reflect"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/types"
)

// A closed object with no properties allows only {}, and strict mode refuses
// an open one and a schema without a type. The answer would lose the map.
func TestResponseSchemaKeepsOpenValues(t *testing.T) {
	for name, property := range map[string]types.PropertyDef{
		"map":          {Type: "object"},
		"nullable map": {Type: "object", Nullable: true},
		"any":          {},
		"nullable any": {Nullable: true},
		"list of maps": {Type: "array", Items: &types.PropertyDef{Type: "object"}},
		"list of any":  {Type: "array", Items: &types.PropertyDef{}},
	} {
		t.Run(name, func(t *testing.T) {
			schema, strict := responseSchema(types.ParameterSchema{Type: "object", Required: []string{"value"},
				Properties: map[string]types.PropertyDef{"value": property}})
			if strict {
				t.Error("strict = true, want false")
			}
			if schema["additionalProperties"] != false {
				t.Errorf("the root is not closed: %v", schema)
			}
			if got, want := schema["properties"].(map[string]any)["value"], any(property.JSONSchema()); !reflect.DeepEqual(got, want) {
				t.Errorf("value = %v, want %v", got, want)
			}
		})
	}
}

func TestResponseSchemaClosesAnEmptyRoot(t *testing.T) {
	schema, strict := responseSchema(types.ParameterSchema{Type: "object"})
	if !strict || schema["additionalProperties"] != false {
		t.Errorf("schema = %v, strict = %v, want a closed strict object", schema, strict)
	}
}
