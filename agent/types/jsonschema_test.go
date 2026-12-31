package types

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestUntypedPropertyHasNoTypeKeyword(t *testing.T) {
	for _, p := range []PropertyDef{{}, {Nullable: true}} {
		if got := p.JSONSchema(); len(got) != 0 {
			t.Errorf("%+v: JSON Schema = %v, want an empty one", p, got)
		}
	}
	want := PropertyDef{Type: SchemaArray, Items: &PropertyDef{Description: "Anything"}}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"type":"array","items":{"description":"Anything"}}` {
		t.Errorf("encoding = %s", raw)
	}
	var got PropertyDef
	if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("decoded %+v, %v, want %+v", got, err, want)
	}
}

func TestParameterSchemaOpen(t *testing.T) {
	closed := PropertyDef{Type: SchemaObject, Properties: map[string]PropertyDef{"name": {Type: SchemaString}}}
	for name, tt := range map[string]struct {
		property PropertyDef
		want     bool
	}{
		"string":               {PropertyDef{Type: SchemaString}, false},
		"object":               {closed, false},
		"list of objects":      {PropertyDef{Type: SchemaArray, Items: &closed}, false},
		"list without items":   {PropertyDef{Type: SchemaArray}, false},
		"no type":              {PropertyDef{}, true},
		"object with any keys": {PropertyDef{Type: SchemaObject}, true},
		"list of any":          {PropertyDef{Type: SchemaArray, Items: &PropertyDef{}}, true},
		"nested any": {PropertyDef{Type: SchemaObject, Properties: map[string]PropertyDef{
			"name": {Type: SchemaString}, "extra": {}}}, true},
	} {
		schema := ParameterSchema{Type: SchemaObject, Properties: map[string]PropertyDef{"value": tt.property}}
		if got := schema.Open(); got != tt.want {
			t.Errorf("%s: Open = %v, want %v", name, got, tt.want)
		}
	}
	if (ParameterSchema{Type: SchemaObject}).Open() {
		t.Error("a schema with no properties is open, want only its properties to count")
	}
}
