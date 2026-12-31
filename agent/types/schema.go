package types

import (
	"cmp"
	"encoding"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"time"
)

// SchemaFrom derives a ParameterSchema from a Go struct type using reflection.
//
// Field mapping rules:
//   - json tag → field name (json:"-" skips the field)
//   - json:"name,omitempty" or json:"name,omitzero" → field is optional (not in
//     required); neither → required
//   - description tag → PropertyDef.Description
//   - enum tag → PropertyDef.Enum (comma-separated values)
//   - Type mapping: string→"string", int*/uint*→"integer", float*→"number",
//     bool→"boolean", slice→"array", struct→"object", map→"object" without
//     properties, any→no type, which accepts every JSON value
//   - []byte→"string", because encoding/json reads it from base64
//   - time.Time→"string", and so is a type with its own UnmarshalText. A type
//     with its own UnmarshalJSON has no type, because only its code knows what
//     it reads. The rule covers field types, not T: T is always described as
//     an object with its fields
//   - json:",string" → "string" on a string, number or boolean field
//   - A type inside itself is described once. The inner occurrence is an
//     object without properties, or an array of any value
//   - A field encoding/json can only decode null into (a channel, a function,
//     a complex number, an interface with methods) is skipped
//   - PropertyDef has no keyword for a date format, base64 or the values of a
//     map. PropertyDef.Description says it, after the text of the tag
//   - Pointer types permit null; omitempty and omitzero control field presence
//   - Nested structs and slice element types are recursed into
//   - Embedded structs follow encoding/json, so a value that fits the schema
//     decodes into T: their fields, and those of embedded pointers to structs,
//     are promoted to the parent, unless a json name keeps the struct nested.
//     When names collide the shallowest field wins, then the one with a json
//     name; if that leaves a tie, the name is dropped
//   - An embedded pointer to an unexported struct is skipped, because
//     encoding/json cannot allocate it
func SchemaFrom[T any]() ParameterSchema {
	var zero T
	t := reflect.TypeOf(zero)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	props, required := structToProperties(t, []reflect.Type{t})
	return ParameterSchema{
		Type:       SchemaObject,
		Required:   required,
		Properties: props,
	}
}

// structToProperties describes the fields of t. path holds the types being
// described, from the root to t itself.
func structToProperties(t reflect.Type, path []reflect.Type) (map[string]PropertyDef, []string) {
	props := make(map[string]PropertyDef)
	var required []string

	for _, f := range jsonFields(t) {
		pd, ok := typeToPropertyDef(f.field.Type, path)
		if !ok {
			continue
		}
		if f.quoted {
			pd = PropertyDef{Type: SchemaString, Nullable: pd.Nullable, Description: quotedDescription + cmp.Or(pd.Type, "value")}
		}
		if !f.optional {
			required = append(required, f.name)
		}

		if desc := f.field.Tag.Get("description"); desc != "" {
			if pd.Description != "" {
				desc = strings.TrimSuffix(desc, ".") + ". " + pd.Description
			}
			pd.Description = desc
		}
		if enum := f.field.Tag.Get("enum"); enum != "" {
			pd.Enum = strings.Split(enum, ",")
		}

		props[f.name] = pd
	}

	return props, required
}

// jsonField is a field encoding/json reads from an object into a struct.
type jsonField struct {
	field    reflect.StructField
	index    []int // path from the root struct, through embedded structs
	name     string
	tagged   bool // name comes from the json tag
	optional bool // omitempty or omitzero is set
	quoted   bool // the ",string" option applies: the value is JSON in a string
	// unreachable means the path crosses an embedded pointer to an unexported
	// struct. encoding/json cannot set such a pointer, but the field still
	// takes part in name collisions.
	unreachable bool
	// tied means another field has the same name, depth and tagged value.
	tied bool
}

// jsonFields lists the fields encoding/json decodes into t, in declaration
// order, with the fields of embedded structs promoted by its rules.
func jsonFields(t reflect.Type) []jsonField {
	type embedded struct {
		typ         reflect.Type
		index       []int
		unreachable bool
		// repeated marks a type already queued. Its fields still collide with
		// the first occurrence's, but its own embedded structs are not
		// followed again, which also ends a cycle.
		repeated bool
	}
	queue := []embedded{{typ: t}}
	seen := map[reflect.Type]bool{t: true}
	dominant := make(map[string]jsonField)

	// The search is breadth first, so a name is always found at its
	// shallowest depth first.
	for len(queue) > 0 {
		parent := queue[0]
		queue = queue[1:]
		for i := range parent.typ.NumField() {
			sf := parent.typ.Field(i)
			structType, isPointer := embeddedStruct(sf)
			tag := sf.Tag.Get("json")
			if tag == "-" || (!sf.IsExported() && structType == nil) {
				continue
			}
			name, opts := parseTag(tag)
			index := append(slices.Clone(parent.index), i)
			unreachable := parent.unreachable || (isPointer && !sf.IsExported())

			if structType != nil && name == "" {
				if !parent.repeated {
					queue = append(queue, embedded{structType, index, unreachable, seen[structType]})
					seen[structType] = true
				}
				continue
			}

			f := jsonField{
				field:       sf,
				index:       index,
				name:        name,
				tagged:      name != "",
				optional:    strings.Contains(opts, "omitempty") || strings.Contains(opts, "omitzero"),
				quoted:      slices.Contains(strings.Split(opts, ","), "string") && quotable(sf.Type),
				unreachable: unreachable,
			}
			if name == "" {
				f.name = sf.Name
			}
			current, found := dominant[f.name]
			switch {
			case !found, len(f.index) == len(current.index) && f.tagged && !current.tagged:
				dominant[f.name] = f
			case len(f.index) == len(current.index) && f.tagged == current.tagged:
				current.tied = true
				dominant[f.name] = current
			}
		}
	}

	fields := make([]jsonField, 0, len(dominant))
	for _, f := range dominant {
		if !f.tied && !f.unreachable {
			fields = append(fields, f)
		}
	}
	slices.SortFunc(fields, func(a, b jsonField) int { return slices.Compare(a.index, b.index) })
	return fields
}

// embeddedStruct returns the struct type f embeds, directly or by pointer, or
// nil when f is not an embedded struct.
func embeddedStruct(f reflect.StructField) (t reflect.Type, isPointer bool) {
	if !f.Anonymous {
		return nil, false
	}
	t = f.Type
	if t.Kind() == reflect.Pointer {
		t, isPointer = t.Elem(), true
	}
	if t.Kind() != reflect.Struct {
		return nil, false
	}
	return t, isPointer
}

// quotable reports whether the ",string" option of a json tag applies to a
// field of type t. encoding/json ignores it on every other type.
func quotable(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer && t.Name() == "" {
		t = t.Elem()
	}
	k := t.Kind()
	return k == reflect.String || (reflect.Bool <= k && k <= reflect.Float64)
}

// Descriptions a derived schema carries where PropertyDef has no keyword for
// what encoding/json needs.
const (
	timeDescription   = "Date and time in RFC 3339 format, for example 2006-01-02T15:04:05Z"
	bytesDescription  = "Base64-encoded bytes"
	quotedDescription = "A string that holds one JSON "
	mapDescription    = "An object with any keys, whose values follow this JSON Schema: "
	structDescription = "Same shape as the enclosing object with the properties "
	nestedDescription = "Same shape as the value that encloses it"
)

var (
	timeType            = reflect.TypeFor[time.Time]()
	numberType          = reflect.TypeFor[json.Number]()
	jsonUnmarshalerType = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// typeToPropertyDef describes the JSON that encoding/json decodes into t. ok
// is false when it decodes nothing but null into t. path holds the types that
// contain t, so a type that contains itself ends the description.
func typeToPropertyDef(t reflect.Type, path []reflect.Type) (property PropertyDef, ok bool) {
	if t.Kind() == reflect.Pointer {
		property, ok = typeToPropertyDef(t.Elem(), path)
		property.Nullable = true
		return property, ok
	}

	switch {
	case t == timeType:
		return PropertyDef{Type: SchemaString, Description: timeDescription}, true
	case t == numberType:
		return PropertyDef{Type: SchemaNumber}, true
	case reflect.PointerTo(t).Implements(jsonUnmarshalerType):
		return PropertyDef{}, true
	case reflect.PointerTo(t).Implements(textUnmarshalerType):
		return PropertyDef{Type: SchemaString}, true
	}

	recursive := containsItself(t, path)
	path = append(slices.Clip(path), t)
	switch t.Kind() {
	case reflect.String:
		return PropertyDef{Type: SchemaString}, true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return PropertyDef{Type: SchemaInteger}, true
	case reflect.Float32, reflect.Float64:
		return PropertyDef{Type: SchemaNumber}, true
	case reflect.Bool:
		return PropertyDef{Type: SchemaBoolean}, true
	case reflect.Interface:
		return PropertyDef{}, t.NumMethod() == 0
	case reflect.Slice, reflect.Array:
		if recursive {
			return PropertyDef{Type: SchemaArray, Items: &PropertyDef{Description: nestedDescription}}, true
		}
		items, ok := typeToPropertyDef(t.Elem(), path)
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 && items.Type == SchemaInteger {
			return PropertyDef{Type: SchemaString, Description: bytesDescription}, true
		}
		return PropertyDef{Type: SchemaArray, Items: &items}, ok
	case reflect.Map:
		if !decodableKey(t.Key()) {
			return PropertyDef{}, false
		}
		if recursive {
			return PropertyDef{Type: SchemaObject, Description: nestedDescription}, true
		}
		property = PropertyDef{Type: SchemaObject}
		value, ok := typeToPropertyDef(t.Elem(), path)
		if value.Type != "" {
			// A derived schema always encodes, and with its keys sorted.
			raw, _ := json.Marshal(value.JSONSchema())
			property.Description = mapDescription + string(raw)
		}
		return property, ok
	case reflect.Struct:
		if recursive {
			return PropertyDef{Type: SchemaObject, Description: recursiveDescription(t)}, true
		}
		props, req := structToProperties(t, path)
		return PropertyDef{Type: SchemaObject, Properties: props, Required: req}, true
	default:
		return PropertyDef{}, false
	}
}

// containsItself reports whether t is on path, so that describing it again
// would never end. A slice or map that a struct leads back to does not count:
// the description goes on to that struct and ends there. What remains is a
// type such as type T []T.
func containsItself(t reflect.Type, path []reflect.Type) bool {
	for _, outer := range slices.Backward(path) {
		if outer == t {
			return true
		}
		if outer.Kind() == reflect.Struct && t.Kind() != reflect.Struct {
			return false
		}
	}
	return false
}

// decodableKey reports whether encoding/json decodes object keys into t.
func decodableKey(t reflect.Type) bool {
	k := t.Kind()
	return k == reflect.String || (reflect.Int <= k && k <= reflect.Uintptr) ||
		reflect.PointerTo(t).Implements(textUnmarshalerType)
}

// recursiveDescription points from the inner occurrence of a struct that
// contains itself to the outer one, which has the full description.
func recursiveDescription(t reflect.Type) string {
	fields := jsonFields(t)
	names := make([]string, len(fields))
	for i, f := range fields {
		names[i] = f.name
	}
	return structDescription + strings.Join(names, ", ")
}

func parseTag(tag string) (string, string) {
	name, opts, _ := strings.Cut(tag, ",")
	return name, opts
}
