package types

import (
	"reflect"
	"slices"
	"strings"
)

// SchemaFrom derives a ParameterSchema from a Go struct type using reflection.
//
// Field mapping rules:
//   - json tag → field name (json:"-" skips the field)
//   - json:"name,omitempty" → field is optional (not in required); no omitempty → required
//   - description tag → PropertyDef.Description
//   - enum tag → PropertyDef.Enum (comma-separated values)
//   - Type mapping: string→"string", int*/uint*→"integer", float*→"number",
//     bool→"boolean", slice→"array", struct→"object"
//   - Pointer types permit null; omitempty still controls field presence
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
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	props, required := structToProperties(t)
	return ParameterSchema{
		Type:       SchemaObject,
		Required:   required,
		Properties: props,
	}
}

func structToProperties(t reflect.Type) (map[string]PropertyDef, []string) {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	props := make(map[string]PropertyDef)
	var required []string

	for _, f := range jsonFields(t) {
		if !f.omitempty {
			required = append(required, f.name)
		}

		pd := typeToPropertyDef(f.field.Type)

		if desc := f.field.Tag.Get("description"); desc != "" {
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
	field     reflect.StructField
	index     []int // path from the root struct, through embedded structs
	name      string
	tagged    bool // name comes from the json tag
	omitempty bool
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
				omitempty:   strings.Contains(opts, "omitempty"),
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

func typeToPropertyDef(t reflect.Type) PropertyDef {
	if t.Kind() == reflect.Pointer {
		property := typeToPropertyDef(t.Elem())
		property.Nullable = true
		return property
	}

	switch t.Kind() {
	case reflect.String:
		return PropertyDef{Type: SchemaString}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return PropertyDef{Type: SchemaInteger}
	case reflect.Float32, reflect.Float64:
		return PropertyDef{Type: SchemaNumber}
	case reflect.Bool:
		return PropertyDef{Type: SchemaBoolean}
	case reflect.Slice, reflect.Array:
		items := typeToPropertyDef(t.Elem())
		return PropertyDef{Type: SchemaArray, Items: &items}
	case reflect.Struct:
		props, req := structToProperties(t)
		return PropertyDef{Type: SchemaObject, Properties: props, Required: req}
	default:
		return PropertyDef{Type: SchemaString}
	}
}

func parseTag(tag string) (string, string) {
	name, opts, _ := strings.Cut(tag, ",")
	return name, opts
}
