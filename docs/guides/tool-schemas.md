# Nullable tool properties

Set `Nullable: true` when a property accepts JSON null.
Keep `Type` as the non-null type. Existing string assignments remain valid.

```go
parameters := types.ParameterSchema{
    Type: "object",
    Required: []string{"id", "assignee_id"},
    Properties: map[string]types.PropertyDef{
        "id":          {Type: "string"},
        "assignee_id": {Type: "string", Nullable: true},
    },
}
```

This definition permits an explicit null assignee, which can mean "remove the assignment" in the tool's contract.
It does not permit omission of `assignee_id`, because the parent schema lists that field as required.

For an optional list filter, omit `assignee_id` from `Required` and retain `Nullable: true`.
The tool can then distinguish an omitted filter from an explicit null filter.

```go
value, present := args["assignee_id"]
switch {
case !present:
    // No assignee filter was supplied.
case value == nil:
    // The caller explicitly requested the null filter.
default:
    // Validate and use the supplied assignee ID.
}
```

## Why a separate flag

Nullability describes a permitted value. Required fields describe presence.
Combining these rules would make it impossible to request a required field whose value can be null.
A separate flag also preserves the existing `Type: "string"` Go API.
This change supports one base type plus null, not arbitrary unions of non-null types.

## Provider encoding

| Boundary | Encoding |
|---|---|
| OpenAI, Anthropic, Ollama | `"type": ["string", "null"]` |
| Google Gemini | `"type": "STRING", "nullable": true` |
| MCP export | Standard JSON Schema type union |
| MCP import | Preserve null in a type array, regardless of its position; `anyOf`/`oneOf` of one schema and null becomes that schema, nullable; local `$defs` references are inlined (`mcp.InlineDefs`) |
| Response cache | Include nullability in the request identity |

Nested properties, nullable objects, and nullable array elements follow the same rule.
OpenAI strict response schemas still close nullable objects and check their required fields.
Anthropic tool schemas preserve the parent required-field list.

A nullable enum permits its listed strings plus null.
For example, `Enum: []string{"open", "closed"}` with `Nullable: true` accepts `"open"`, `"closed"`, and `null`.
Other strings remain invalid.
JSON Schema needs null in the enum as well as the type union. See the [enum reference](https://json-schema.org/understanding-json-schema/reference/enum).

Use `PropertyDef.JSONSchema()` to obtain the provider-neutral JSON Schema map.
Ordinary `json.Marshal(PropertyDef)` retains the Go definition format, including the nullable flag.
It is not a substitute for `JSONSchema()` at a standard JSON Schema boundary.

## Struct-derived schemas

`SchemaFrom` marks pointer fields as nullable.
A field is required unless its tag has `omitempty` or `omitzero`.
Pointer elements inside arrays and nested objects also retain nullability.

```go
type Request struct {
    Owner  *string `json:"owner"`            // Required; string or null.
    Filter *string `json:"filter,omitempty"` // Optional; string or null.
    Label  string  `json:"label,omitempty"`  // Optional; string only.
}
```

Existing pointer-derived schemas now advertise null explicitly.
Non-pointer fields keep their previous type behavior.
A plain pointer cannot distinguish absent from null after Go struct decoding; use the argument map when that distinction matters.

### Embedded structs

`SchemaFrom` follows the rules of `encoding/json`, so a value that fits the schema decodes without loss.

```go
type Paging struct {
    Limit int `json:"limit,omitempty"`
}

type Search struct {
    Query  string `json:"query"`
    Paging                       // Promoted: "limit" sits beside "query".
}

type NamedSearch struct {
    Query  string `json:"query"`
    Paging `json:"paging"`       // Nested: {"query": ..., "paging": {"limit": ...}}.
}
```

| Embedded field | Schema |
|---|---|
| Struct, or pointer to a struct | Its fields are promoted. Each field's own `omitempty` or `omitzero` tag decides whether it is required. |
| Struct with a `json` name | One nested object with that name. |
| Unexported struct | Its exported fields are promoted. |
| Pointer to an unexported struct | Skipped, because `encoding/json` cannot allocate it. |
| Exported type that is not a struct | One property with the type's name. |
| Unexported type that is not a struct | Skipped. |

When two fields have the same name, the shallower field wins.
At the same depth, a field with a `json` name wins over one without.
If the two still tie, the schema has neither.

### Field types

A derived schema describes the JSON that `encoding/json` decodes into the field.

| Field type | Schema |
|---|---|
| `time.Time` | `string`. The description names the RFC 3339 format. |
| `[]byte` | `string`. The description says base64. A `[4]byte` array stays an array of integers. |
| `map[string]T` | `object` without `properties`. The description holds the JSON Schema of `T`. Keys can also be integers or types with `UnmarshalText`. |
| `any`, `json.RawMessage` | No `type`: every JSON value fits. |
| Type with its own `UnmarshalJSON` | No `type`, because only its code knows what it reads. |
| Type with its own `UnmarshalText` | `string` |
| `json.Number` | `number` |
| Text, number or boolean with `json:",string"` | `string`. The description names the JSON type inside it. |
| Struct inside itself, such as `Children []Node` | Described once. The inner one is an `object` whose description lists the property names. |
| Channel, function, complex number, interface with methods | Skipped, because only null decodes. |

`PropertyDef` has no keyword for a date format, base64 or the values of a map, so the description carries them.
It follows the text of the field's own `description` tag:

```go
type Report struct {
    Start  time.Time      `json:"start,omitzero" description:"Start of the window"` // Optional.
    Scores map[string]int `json:"scores"`
}
```

```json
{
  "start":  {"type": "string", "description": "Start of the window. Date and time in RFC 3339 format, for example 2006-01-02T15:04:05Z"},
  "scores": {"type": "object", "description": "An object with any keys, whose values follow this JSON Schema: {\"type\":\"integer\"}"}
}
```

A type with its own `UnmarshalJSON` loses its properties in the schema, even when it reads its own fields.
Say what it reads in the `description` tag, or set the schema by hand.
This rule covers fields. The type passed to `SchemaFrom` is always described as an object with its fields.

`ValidateJSON` and `ValidateToolArgs` do not read descriptions. A wrong date, bad base64 or a wrong map value fails when the arguments are decoded.

## Open values

An open value is a property with an empty `Type`, or an object with no properties. `ParameterSchema.Open` reports whether a schema has one.
An empty `Type` accepts every value, and `JSONSchema()` leaves out the `type` keyword for it.

| Boundary | Open value |
|---|---|
| Tools on OpenAI, Anthropic, Ollama | Sent as is. |
| Google Gemini | The whole schema is sent as standard JSON Schema (`parametersJsonSchema`, `responseJsonSchema`), because `Schema` needs a type and properties. |
| OpenAI response schema | The object stays open and the schema is sent non-strict. |
| Anthropic response schema | Claude can return only `{}` for the object, because every object must be closed. |

`OutputAuto` therefore picks the `final_answer` tool for a schema with an open value.
With `OutputNative` on Anthropic, use a list of key and value pairs instead of a map.

## Verification and limits

Tests validate missing, null, valid string, invalid string, and wrong-type values against the generated JSON Schema.
Provider tests inspect serialized tool definitions. Other tests cover nested fields, strict responses, MCP conversion, and cache identity.
These checks need no API key.

A schema describes permitted input. The tool must still validate the actual arguments and apply its own domain rules.
The tests do not claim that every live model or server follows the schema correctly.
Consumers pinned to an older humagen release need an upgrade and must set the nullable flag in their contract conversion.
