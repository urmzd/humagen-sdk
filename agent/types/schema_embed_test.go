package types

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"
)

type embedPicks struct {
	Who  []string `json:"who,omitempty" description:"People to ask"`
	Mode string   `json:"mode" enum:"fast,slow"`
}

type EmbedPicks struct {
	Who  []string `json:"who,omitempty" description:"People to ask"`
	Mode string   `json:"mode" enum:"fast,slow"`
}

type EmbedMiddle struct {
	EmbedPicks
	Level int `json:"level"`
}

// EmbedLeft and EmbedRight both declare Shared, at the same depth. It has no
// JSON tag, because go vet rejects a repeated one.
type EmbedLeft struct {
	Shared string
	Left   string `json:"left"`
}

type EmbedRight struct {
	Shared int
	Right  string `json:"right"`
}

// EmbedUntagged and EmbedTagged both produce the name "Label".
type EmbedUntagged struct{ Label string }

type EmbedTagged struct {
	Other int `json:"Label"`
}

type EmbedCycle struct {
	*EmbedCycle
	Name string `json:"name"`
}

type EmbedName string

type embedHidden string

// checkEmbedSchema derives T's schema and compares it with want, the required
// flag of each property. It then builds a value that sets every property the
// schema declares and requires that decoding it into T loses nothing.
func checkEmbedSchema[T any](want map[string]bool) func(*testing.T) {
	return func(t *testing.T) {
		schema := SchemaFrom[T]()
		got := make(map[string]bool, len(schema.Properties))
		for name := range schema.Properties {
			got[name] = slices.Contains(schema.Required, name)
		}
		if !maps.Equal(got, want) {
			t.Errorf("properties (name: required) = %v, want %v", got, want)
		}
		for _, name := range schema.Required {
			if _, ok := schema.Properties[name]; !ok {
				t.Errorf("required %q is not a property", name)
			}
		}

		value := sampleValue(PropertyDef{Type: schema.Type, Properties: schema.Properties})
		if err := ValidateJSON(schema, value); err != nil {
			t.Fatalf("sample does not follow the schema: %v", err)
		}
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var decoded T
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&decoded); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		again, err := json.Marshal(decoded)
		if err != nil {
			t.Fatal(err)
		}
		var kept any
		if err := json.Unmarshal(again, &kept); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(kept, value) {
			t.Errorf("decoding lost data: sent %s, kept %s", raw, again)
		}
	}
}

// sampleValue returns a non-zero value that follows p, in the types
// encoding/json decodes into an any.
func sampleValue(p PropertyDef) any {
	switch {
	case len(p.Enum) > 0:
		return p.Enum[0]
	case p.Type == SchemaObject:
		object := make(map[string]any, len(p.Properties))
		for name, property := range p.Properties {
			object[name] = sampleValue(property)
		}
		return object
	case p.Type == SchemaArray:
		return []any{sampleValue(*p.Items)}
	case p.Type == SchemaInteger, p.Type == SchemaNumber:
		return float64(7)
	case p.Type == SchemaBoolean:
		return true
	default:
		return "sample"
	}
}

func TestSchemaFromEmbedded(t *testing.T) {
	type byValue struct {
		Text string `json:"text"`
		EmbedPicks
	}
	type byPointer struct {
		Text string `json:"text"`
		*EmbedPicks
	}
	type unexportedStruct struct {
		Text string `json:"text"`
		embedPicks
	}
	type twoLevels struct {
		Text string `json:"text"`
		*EmbedMiddle
	}
	type emptyName struct {
		Text       string `json:"text"`
		EmbedPicks `json:",omitempty"`
	}
	type named struct {
		Text       string `json:"text"`
		EmbedPicks `json:"picks"`
	}
	type namedPointer struct {
		Text        string `json:"text"`
		*EmbedPicks `json:"picks,omitempty"`
	}
	type namedUnexported struct {
		Text       string `json:"text"`
		embedPicks `json:"picks"`
	}
	type dashed struct {
		Text       string `json:"text"`
		EmbedPicks `json:"-"`
	}
	type nonStruct struct {
		Text string `json:"text"`
		EmbedName
		embedHidden
	}
	_ = nonStruct{embedHidden: "set only from Go"}
	type nested struct {
		Text  string    `json:"text"`
		Inner byValue   `json:"inner"`
		List  []byValue `json:"list"`
	}
	type shallowWins struct {
		EmbedPicks
		Mode int `json:"mode,omitempty"`
	}
	type sameDepth struct {
		EmbedLeft
		EmbedRight
	}
	type tagWins struct {
		EmbedUntagged
		EmbedTagged
	}
	type shallowOverTie struct {
		EmbedLeft
		EmbedRight
		Shared bool
	}
	type sharedLeft struct{ EmbedUntagged }
	type sharedRight struct{ EmbedUntagged }
	type sameTypeTwice struct {
		Text string `json:"text"`
		sharedLeft
		sharedRight
	}

	tests := []struct {
		name string
		run  func(*testing.T)
	}{
		{"value", checkEmbedSchema[byValue](map[string]bool{"text": true, "who": false, "mode": true})},
		{"pointer", checkEmbedSchema[byPointer](map[string]bool{"text": true, "who": false, "mode": true})},
		{"unexported struct", checkEmbedSchema[unexportedStruct](map[string]bool{"text": true, "who": false, "mode": true})},
		{"two levels", checkEmbedSchema[twoLevels](map[string]bool{"text": true, "who": false, "mode": true, "level": true})},
		{"tag without a name", checkEmbedSchema[emptyName](map[string]bool{"text": true, "who": false, "mode": true})},
		{"JSON name keeps it nested", checkEmbedSchema[named](map[string]bool{"text": true, "picks": true})},
		{"JSON name on a pointer", checkEmbedSchema[namedPointer](map[string]bool{"text": true, "picks": false})},
		{"JSON name on an unexported struct", checkEmbedSchema[namedUnexported](map[string]bool{"text": true, "picks": true})},
		{"skipped with a dash", checkEmbedSchema[dashed](map[string]bool{"text": true})},
		{"non-struct types", checkEmbedSchema[nonStruct](map[string]bool{"text": true, "EmbedName": true})},
		{"inside nested structs", checkEmbedSchema[nested](map[string]bool{"text": true, "inner": true, "list": true})},
		{"shallower field wins", checkEmbedSchema[shallowWins](map[string]bool{"who": false, "mode": false})},
		{"same depth hides both", checkEmbedSchema[sameDepth](map[string]bool{"left": true, "right": true})},
		{"same depth, one JSON name", checkEmbedSchema[tagWins](map[string]bool{"Label": true})},
		{"shallower field settles a tie", checkEmbedSchema[shallowOverTie](map[string]bool{"left": true, "right": true, "Shared": true})},
		{"same type on two paths", checkEmbedSchema[sameTypeTwice](map[string]bool{"text": true})},
		{"cycle", checkEmbedSchema[EmbedCycle](map[string]bool{"name": true})},
	}
	for _, tt := range tests {
		t.Run(tt.name, tt.run)
	}

	if got := SchemaFrom[shallowWins]().Properties["mode"].Type; got != SchemaInteger {
		t.Errorf("shallower mode type = %q, want %q", got, SchemaInteger)
	}
	if got := SchemaFrom[tagWins]().Properties["Label"].Type; got != SchemaInteger {
		t.Errorf("tagged Label type = %q, want %q", got, SchemaInteger)
	}
	promoted := SchemaFrom[byPointer]().Properties
	if promoted["who"].Description != "People to ask" || !slices.Equal(promoted["mode"].Enum, []string{"fast", "slow"}) {
		t.Errorf("promoted fields lost their tags: %+v", promoted)
	}
	if !SchemaFrom[namedPointer]().Properties["picks"].Nullable {
		t.Error("named embedded pointer is not nullable")
	}
}

// Declaration order keeps the schema, and so types.DefinitionHash, stable.
func TestSchemaFromEmbeddedKeepsDeclarationOrder(t *testing.T) {
	type answer struct {
		First string `json:"first"`
		EmbedMiddle
		Last string `json:"last"`
	}
	want := []string{"first", "mode", "level", "last"}
	if got := SchemaFrom[answer]().Required; !slices.Equal(got, want) {
		t.Errorf("required = %v, want %v", got, want)
	}
}

// encoding/json cannot allocate an embedded pointer to an unexported struct:
// it fails, or panics when the pointer has a JSON name. The schema must not
// ask for a value that cannot be decoded.
func TestSchemaFromOmitsEmbeddedPointerToUnexportedStruct(t *testing.T) {
	type plain struct {
		Text string `json:"text"`
		*embedPicks
	}
	type named struct {
		Text        string `json:"text"`
		*embedPicks `json:"picks,omitempty"`
	}
	t.Run("plain", checkEmbedSchema[plain](map[string]bool{"text": true}))
	t.Run("JSON name", checkEmbedSchema[named](map[string]bool{"text": true}))
}
