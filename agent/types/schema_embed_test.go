package types

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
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

// FieldText reads a JSON string although its kind is an integer.
type FieldText int

func (f *FieldText) UnmarshalText(text []byte) error {
	*f = FieldText(len(text))
	return nil
}

func (f FieldText) MarshalText() ([]byte, error) {
	return []byte("sample"[:f]), nil
}

// FieldKey is a struct, so it is a map key only through its text form.
type FieldKey struct{ text string }

func (f *FieldKey) UnmarshalText(text []byte) error {
	f.text = string(text)
	return nil
}

func (f FieldKey) MarshalText() ([]byte, error) { return []byte(f.text), nil }

// FieldTextByte is a byte with its own text form, so a slice of it is an array
// of strings and not base64.
type FieldTextByte byte

func (f *FieldTextByte) UnmarshalText(text []byte) error {
	*f = FieldTextByte(len(text))
	return nil
}

func (f FieldTextByte) MarshalText() ([]byte, error) {
	return []byte("sample"[:f]), nil
}

// FieldJSON keeps the JSON it reads, whatever that is.
type FieldJSON struct{ raw string }

func (f *FieldJSON) UnmarshalJSON(raw []byte) error {
	f.raw = string(raw)
	return nil
}

func (f FieldJSON) MarshalJSON() ([]byte, error) { return []byte(f.raw), nil }

// FieldNode, FieldLeft, FieldList and FieldTree contain themselves.
type FieldNode struct {
	Name     string                `json:"name,omitempty"`
	Next     *FieldNode            `json:"next,omitempty"`
	Children []FieldNode           `json:"children,omitempty"`
	ByName   map[string]*FieldNode `json:"by_name,omitempty"`
}

type FieldLeft struct {
	Right *FieldRight `json:"right,omitempty"`
}

type FieldRight struct {
	Label string      `json:"label,omitempty"`
	Left  []FieldLeft `json:"left,omitempty"`
}

type FieldList []FieldList

type FieldTree map[string]FieldTree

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
		if err := validateStandard(schema, value); err != nil {
			t.Fatalf("sample does not follow the standard JSON Schema: %v", err)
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

// validateStandard checks value against the JSON Schema providers are sent.
func validateStandard(schema ParameterSchema, value any) error {
	raw, err := json.Marshal(PropertyDef{Type: schema.Type, Properties: schema.Properties, Required: schema.Required}.JSONSchema())
	if err != nil {
		return err
	}
	var standard jsonschema.Schema
	if err := json.Unmarshal(raw, &standard); err != nil {
		return err
	}
	resolved, err := standard.Resolve(nil)
	if err != nil {
		return err
	}
	return resolved.Validate(value)
}

// sampleValue returns a value that follows p and its description, in the types
// encoding/json decodes into an any. It is not zero, except for an object that
// p says nothing about.
func sampleValue(p PropertyDef) any {
	if len(p.Enum) > 0 {
		return p.Enum[0]
	}
	if _, inner, ok := strings.Cut(p.Description, "A string that holds one JSON "); ok {
		raw, err := json.Marshal(sampleValue(PropertyDef{Type: inner}))
		if err != nil {
			panic(err)
		}
		return string(raw)
	}
	if _, raw, ok := strings.Cut(p.Description, "whose values follow this JSON Schema: "); ok {
		var value PropertyDef
		if err := json.Unmarshal([]byte(raw), &value); err != nil {
			panic(err)
		}
		return map[string]any{"7": sampleValue(value)}
	}
	switch {
	case p.Type == "" && strings.HasPrefix(p.Description, "Same shape as the value"):
		return []any{} // Only a list inside itself has items without a type.
	case p.Type == "":
		return map[string]any{"any": []any{"value", float64(7), nil}}
	case strings.Contains(p.Description, "RFC 3339"):
		return "2026-01-02T03:04:05Z"
	case strings.Contains(p.Description, "Base64"):
		return "c2FtcGxl"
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

func TestSchemaFromFieldTypes(t *testing.T) {
	type times struct {
		At    time.Time   `json:"at"`
		Until *time.Time  `json:"until,omitempty"`
		Days  []time.Time `json:"days"`
	}
	type maps struct {
		Text   map[string]string         `json:"text"`
		Count  map[string]int            `json:"count"`
		ByID   map[int]bool              `json:"by_id"`
		Any    map[string]any            `json:"any"`
		Lists  *map[string][]string      `json:"lists"`
		Times  map[string]time.Time      `json:"times"`
		Picks  map[string]EmbedPicks     `json:"picks"`
		Nested map[string]map[string]int `json:"nested"`
		ByText map[FieldKey]string       `json:"by_text,omitempty"`
	}
	type bytes struct {
		Slice    []byte          `json:"slice"`
		Pointer  *[]byte         `json:"pointer"`
		Many     [][]byte        `json:"many"`
		Array    [1]byte         `json:"array"`
		TextByte []FieldTextByte `json:"text_byte"`
	}
	type anyValue struct {
		Any     any               `json:"any"`
		Raw     json.RawMessage   `json:"raw"`
		Pointer *json.RawMessage  `json:"pointer"`
		Many    []json.RawMessage `json:"many"`
		Own     FieldJSON         `json:"own"`
	}
	type text struct {
		Value   FieldText   `json:"value"`
		Pointer *FieldText  `json:"pointer"`
		Many    []FieldText `json:"many"`
	}
	type numbers struct {
		Number  json.Number `json:"number"`
		Address uintptr     `json:"address"`
	}
	type quoted struct {
		Int     int     `json:"int,string"`
		Pointer *int    `json:"pointer,omitempty,string"`
		Float   float64 `json:"float,string"`
		Bool    bool    `json:"bool,string"`
		Text    string  `json:"text,string"`
		Ignored []int   `json:"ignored,string"` //nolint:staticcheck // encoding/json ignores the option here
	}
	type optional struct {
		At      time.Time  `json:"at,omitzero"`
		Pointer *time.Time `json:"pointer,omitzero"`
		Both    string     `json:"both,omitempty,omitzero"`
		Quoted  int        `json:"quoted,omitzero,string"`
		NoName  EmbedPicks `json:",omitzero"`
		Always  string     `json:"always"`
	}
	type undecodable struct {
		Text  string                   `json:"text"`
		Error error                    `json:"error,omitempty"`
		Named interface{ Name() }      `json:"named,omitempty"`
		Many  []error                  `json:"many,omitempty"`
		Map   map[string]error         `json:"map,omitempty"`
		Key   map[[2]int]string        `json:"key,omitempty"`
		Point *map[struct{ X int }]int `json:"point,omitempty"`
	}
	type recursive struct {
		Node FieldNode   `json:"node"`
		Many []FieldNode `json:"many"`
		List FieldList   `json:"list,omitempty"`
		Tree FieldTree   `json:"tree"`
	}

	tests := []struct {
		name string
		run  func(*testing.T)
	}{
		{"time", checkEmbedSchema[times](map[string]bool{"at": true, "until": false, "days": true})},
		{"map", checkEmbedSchema[maps](map[string]bool{"text": true, "count": true, "by_id": true, "any": true, "lists": true, "times": true, "picks": true, "nested": true, "by_text": false})},
		{"bytes", checkEmbedSchema[bytes](map[string]bool{"slice": true, "pointer": true, "many": true, "array": true, "text_byte": true})},
		{"any value", checkEmbedSchema[anyValue](map[string]bool{"any": true, "raw": true, "pointer": true, "many": true, "own": true})},
		{"own UnmarshalText", checkEmbedSchema[text](map[string]bool{"value": true, "pointer": true, "many": true})},
		{"number types", checkEmbedSchema[numbers](map[string]bool{"number": true, "address": true})},
		{"string option", checkEmbedSchema[quoted](map[string]bool{"int": true, "pointer": false, "float": true, "bool": true, "text": true, "ignored": true})},
		{"omitzero option", checkEmbedSchema[optional](map[string]bool{"at": false, "pointer": false, "both": false, "quoted": false, "NoName": false, "always": true})},
		{"nothing but null", checkEmbedSchema[undecodable](map[string]bool{"text": true})},
		{"recursive root", checkEmbedSchema[FieldNode](map[string]bool{"name": false, "next": false, "children": false, "by_name": false})},
		{"recursive through another struct", checkEmbedSchema[FieldLeft](map[string]bool{"right": false})},
		{"recursive field", checkEmbedSchema[recursive](map[string]bool{"node": true, "many": true, "list": false, "tree": true})},
	}
	for _, tt := range tests {
		t.Run(tt.name, tt.run)
	}
}

// The placeholders of a recursive type name the shape they stand for.
func TestSchemaFromEndsRecursion(t *testing.T) {
	root := SchemaFrom[FieldNode]()
	const same = "Same shape as the enclosing object with the properties name, next, children, by_name"
	want := PropertyDef{Type: SchemaObject, Description: same}
	if got := *root.Properties["children"].Items; !reflect.DeepEqual(got, want) {
		t.Errorf("child of the root = %+v, want %+v", got, want)
	}
	want.Nullable = true
	if got := root.Properties["next"]; !reflect.DeepEqual(got, want) {
		t.Errorf("next = %+v, want %+v", got, want)
	}

	// The walk goes through a list and a pointer it has seen before, so the
	// placeholder is the struct and not the list or the pointer.
	type box struct {
		Nodes []FieldNode `json:"nodes"`
		Node  *FieldNode  `json:"node"`
	}
	fields := SchemaFrom[box]().Properties
	for name, node := range map[string]PropertyDef{"nodes": *fields["nodes"].Items, "node": fields["node"]} {
		if got := node.Properties["children"].Items; got == nil || got.Description != same {
			t.Errorf("%s: children items = %+v, want the description %q", name, got, same)
		}
		if got := node.Properties["next"].Description; got != same {
			t.Errorf("%s: next description = %q, want %q", name, got, same)
		}
	}

	// The same type side by side is not recursion.
	type pair struct {
		First  EmbedPicks `json:"first"`
		Second EmbedPicks `json:"second"`
	}
	fields = SchemaFrom[pair]().Properties
	if !reflect.DeepEqual(fields["first"], fields["second"]) || len(fields["second"].Properties) != 2 {
		t.Errorf("second = %+v, want the full schema of the first", fields["second"])
	}
}

// A channel cannot be encoded either, so the round trip cannot cover it.
func TestSchemaFromSkipsUndecodableKinds(t *testing.T) {
	type input struct {
		Text    string       `json:"text"`
		Done    chan int     `json:"done"`
		Run     func()       `json:"run"`
		Complex complex128   `json:"complex"`
		Many    [2]chan int  `json:"many"`
		Pointer *func() bool `json:"pointer"`
	}
	schema := SchemaFrom[input]()
	if len(schema.Properties) != 1 || !slices.Equal(schema.Required, []string{"text"}) {
		t.Errorf("schema = %+v, want only text", schema)
	}
	var decoded input
	if err := json.Unmarshal([]byte(`{"done":"x"}`), &decoded); err == nil {
		t.Error("encoding/json decoded a channel")
	}
}

func TestSchemaFromKeepsTagsOnFieldTypes(t *testing.T) {
	type input struct {
		Start time.Time      `json:"start" description:"Start of the window."`
		Data  []byte         `json:"data" description:"File content"`
		Extra any            `json:"extra" description:"Extra settings"`
		Level FieldJSON      `json:"level" enum:"low,high"`
		Score map[string]int `json:"score" description:"Score by player"`
	}
	fields := SchemaFrom[input]().Properties
	for name, want := range map[string]string{
		"start": "Start of the window. Date and time in RFC 3339 format, for example 2006-01-02T15:04:05Z",
		"data":  "File content. Base64-encoded bytes",
		"extra": "Extra settings",
		"score": `Score by player. An object with any keys, whose values follow this JSON Schema: {"type":"integer"}`,
	} {
		if got := fields[name].Description; got != want {
			t.Errorf("%s description = %q, want %q", name, got, want)
		}
	}
	if got := fields["level"].Enum; !slices.Equal(got, []string{"low", "high"}) {
		t.Errorf("level enum = %v", got)
	}
}

// The hash is the version of every tool agent.Func builds, so a change to it
// for types whose schema was right adds a revision of each such tool.
func TestSchemaFromKeepsDefinitionHash(t *testing.T) {
	type inner struct {
		ID    int64    `json:"id"`
		Ratio *float32 `json:"ratio,omitempty" description:"Share of the total."`
	}
	type input struct {
		EmbedMiddle
		Text   string        `json:"text" description:"Text to read"`
		Kind   EmbedName     `json:"kind" enum:"a,b"`
		Flag   *bool         `json:"flag"`
		Small  uint8         `json:"small"`
		Digest [2]byte       `json:"digest"`
		Wait   time.Duration `json:"wait"`
		Names  []string      `json:"names,omitempty"`
		Rows   []*inner      `json:"rows"`
		Grid   [][]float64   `json:"grid"`
		Inner  inner         `json:"inner"`
		Empty  struct{}      `json:"empty"`
		Hidden string        `json:"-"`
		NoTag  uint
	}
	def := ToolDef{Name: "tool", Description: "A tool", Parameters: SchemaFrom[input]()}
	if got := DefinitionHash(def); got != "4c782b469ed4e44d" {
		t.Errorf("hash = %s, want the one from before field types followed encoding/json", got)
	}
}

// A narrower schema than encoding/json needs would refuse a value T can hold.
func TestSchemaFromAnyValueAcceptsEveryJSONType(t *testing.T) {
	type input struct {
		Any any             `json:"any"`
		Raw json.RawMessage `json:"raw"`
		Own FieldJSON       `json:"own"`
	}
	schema := SchemaFrom[input]()
	for _, value := range []any{"text", float64(1.5), true, nil, []any{"a", float64(1)}, map[string]any{"a": nil}} {
		args := map[string]any{"any": value, "raw": value, "own": value}
		if err := ValidateJSON(schema, args); err != nil {
			t.Errorf("ValidateJSON: %v", err)
		}
		if err := ValidateToolArgs(schema, args); err != nil {
			t.Errorf("ValidateToolArgs: %v", err)
		}
		if err := validateStandard(schema, args); err != nil {
			t.Errorf("standard JSON Schema: %v", err)
		}
	}
}
