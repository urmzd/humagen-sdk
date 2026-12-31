package agenttest_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/urmzd/humagen-sdk/agent"
	"github.com/urmzd/humagen-sdk/agent/agenttest"
	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/internal/must"
)

type searchInput struct {
	Query  string   `json:"query" description:"what to look for"`
	Limit  int      `json:"limit,omitempty"`
	Sort   string   `json:"sort,omitempty" enum:"relevance,date"`
	Tags   []string `json:"tags,omitempty"`
	Filter *struct {
		Exact bool    `json:"exact"`
		Score float64 `json:"score,omitempty"`
	} `json:"filter,omitempty"`
}

func searchTool(calls *[]searchInput) types.Tool {
	return agent.Func("search", "search the index", func(_ agent.RunContext[agent.NoDeps], in searchInput) (string, error) {
		*calls = append(*calls, in)
		return "3 hits for " + in.Query, nil
	}, agent.Capability(types.ToolCapabilityRead))
}

func TestToolCallEmulatorDrivesTheToolLoop(t *testing.T) {
	var searches []searchInput
	clock := &agenttest.MockTool{
		Def:    types.ToolDef{Name: "clock", Parameters: types.ParameterSchema{Type: types.SchemaObject}},
		Result: "12:00",
	}
	em := agenttest.NewToolCallEmulator(agenttest.EmulatorConfig{})
	a := must.Get(agent.New(agent.Config{Provider: em, Tools: types.NewToolRegistry(searchTool(&searches), clock)}))
	text, err := agent.CollectText(a.Invoke(context.Background(), []types.Message{types.UserMsg(types.Text("go"))}))
	if err != nil {
		t.Fatal(err)
	}
	// Strict decoding in agent.Func accepted the generated arguments.
	if len(searches) != 1 || clock.CallCount() != 1 {
		t.Fatalf("searches = %+v, clock calls %d", searches, clock.CallCount())
	}
	in := searches[0]
	if in.Query == "" || in.Limit != 1 || in.Sort != "relevance" || len(in.Tags) != 1 || in.Filter == nil || !in.Filter.Exact {
		t.Fatalf("search arguments = %+v", in)
	}
	for _, line := range []string{"search: 3 hits for sample query", "clock: 12:00"} {
		if !strings.Contains(text, line) {
			t.Errorf("answer %q lacks %q", text, line)
		}
	}
	if em.CallCount() != 2 {
		t.Fatalf("model calls = %d, want a tool turn and an answer", em.CallCount())
	}
}

func TestToolCallEmulatorOptions(t *testing.T) {
	var searches []searchInput
	clock := &agenttest.MockTool{Def: types.ToolDef{Name: "clock", Parameters: types.ParameterSchema{Type: types.SchemaObject}}}
	em := agenttest.NewToolCallEmulator(agenttest.EmulatorConfig{
		Tools: []string{"search"}, Rounds: 2, RequiredOnly: true, Answer: "finished",
		Usage: &types.UsageDelta{PromptTokens: 5, CompletionTokens: 2},
	})
	a := must.Get(agent.New(agent.Config{Provider: em, Tools: types.NewToolRegistry(searchTool(&searches), clock)}))
	tr, err := agent.Collect(a.Invoke(context.Background(), []types.Message{types.UserMsg(types.Text("go"))}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Text != "finished" || len(searches) != 2 || clock.CallCount() != 0 {
		t.Fatalf("text %q, searches %+v, clock %d", tr.Text, searches, clock.CallCount())
	}
	if !reflect.DeepEqual(searches[0], searchInput{Query: "sample query"}) {
		t.Fatalf("required-only arguments = %+v", searches[0])
	}
	if tr.Usage.TotalTokens != 21 {
		t.Fatalf("usage = %+v", tr.Usage)
	}
}

func TestToolCallEmulatorHonorsToolChoice(t *testing.T) {
	var searches []searchInput
	clock := &agenttest.MockTool{Def: types.ToolDef{Name: "clock", Parameters: types.ParameterSchema{Type: types.SchemaObject}}, Result: "12:00"}
	tools := types.NewToolRegistry(searchTool(&searches), clock)

	em := agenttest.NewToolCallEmulator(agenttest.EmulatorConfig{})
	a := must.Get(agent.New(agent.Config{Provider: em, Tools: tools},
		agent.WithToolChoice(types.ToolChoice{Mode: types.ToolChoiceNamed, Name: "clock"})))
	if _, err := agent.CollectText(a.Invoke(context.Background(), []types.Message{types.UserMsg(types.Text("go"))})); err != nil {
		t.Fatal(err)
	}
	if clock.CallCount() != 1 || len(searches) != 0 {
		t.Fatalf("named choice: clock %d, searches %d", clock.CallCount(), len(searches))
	}

	em = agenttest.NewToolCallEmulator(agenttest.EmulatorConfig{Answer: "no tools"})
	a = must.Get(agent.New(agent.Config{Provider: em, Tools: tools},
		agent.WithToolChoice(types.ToolChoice{Mode: types.ToolChoiceNone})))
	text, err := agent.CollectText(a.Invoke(context.Background(), []types.Message{types.UserMsg(types.Text("go"))}))
	if err != nil || text != "no tools" || clock.CallCount() != 1 {
		t.Fatalf("none choice: text %q, err %v, clock %d", text, err, clock.CallCount())
	}
}

func TestToolCallEmulatorAnswersASchema(t *testing.T) {
	type report struct {
		Title string   `json:"title"`
		Count int      `json:"count"`
		Tags  []string `json:"tags"`
	}
	em := agenttest.NewToolCallEmulator(agenttest.EmulatorConfig{})
	got, _, err := agent.Structured(context.Background(), must.Get(agent.New(agent.Config{Provider: em})),
		[]types.Message{types.UserMsg(types.Text("report"))}, agent.OutputSpec[report]{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Title == "" || got.Count != 1 || len(got.Tags) != 1 {
		t.Fatalf("report = %+v", got)
	}
}

func TestToolCallEmulatorReportsCatalogCapabilities(t *testing.T) {
	em := agenttest.NewToolCallEmulator(agenttest.EmulatorConfig{})
	em.Caps = &types.ModelCapabilities{Provider: "emulator", Model: "no-tools", Known: true,
		Caps: map[types.Capability]bool{types.CapStreaming: true}}
	clock := &agenttest.MockTool{Def: types.ToolDef{Name: "clock", Parameters: types.ParameterSchema{Type: types.SchemaObject}}}
	a := must.Get(agent.New(agent.Config{Provider: em, Tools: types.NewToolRegistry(clock)}))
	if _, err := agent.CollectText(a.Invoke(context.Background(), []types.Message{types.UserMsg(types.Text("go"))})); err == nil {
		t.Fatal("a model declared without tools was offered tools")
	}
	if clock.CallCount() != 0 {
		t.Fatal("the tool ran")
	}
}

// The type of a date or of bytes is only string. The emulator reads the format
// from the description, so its arguments decode.
func TestToolCallEmulatorFillsDatesAndBytes(t *testing.T) {
	type event struct {
		Start  time.Time   `json:"start"`
		End    *time.Time  `json:"end,omitzero" description:"End of the event."`
		Days   []time.Time `json:"days"`
		Body   []byte      `json:"body" description:"File content"`
		Chunks [][]byte    `json:"chunks"`
		Title  string      `json:"title" description:"Date and time in the title"`
	}
	var got []event
	save := agent.Func("save", "save an event", func(_ agent.RunContext[agent.NoDeps], in event) (string, error) {
		got = append(got, in)
		return "saved", nil
	})
	em := agenttest.NewToolCallEmulator(agenttest.EmulatorConfig{})
	a := must.Get(agent.New(agent.Config{Provider: em, Tools: types.NewToolRegistry(save)}))
	text, err := agent.CollectText(a.Invoke(context.Background(), []types.Message{types.UserMsg(types.Text("go"))}))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("the tool ran %d times, want 1; answer %q", len(got), text)
	}
	at := time.Date(2006, 1, 2, 15, 4, 5, 0, time.UTC)
	want := event{Start: at, End: &at, Days: []time.Time{at}, Body: []byte("sample body"), Chunks: [][]byte{[]byte("sample chunks")}, Title: "sample title"}
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("decoded input = %+v, want %+v", got[0], want)
	}
}

// The ",string" option of a json tag puts the JSON of the value in a string.
func TestToolCallEmulatorFillsTheStringOption(t *testing.T) {
	type order struct {
		ID      int64       `json:"id,string" description:"Order number."`
		Units   *uint8      `json:"units,omitempty,string"`
		Price   float64     `json:"price,string"`
		Paid    bool        `json:"paid,string"`
		Note    string      `json:"note,string"`
		Number  json.Number `json:"number,string"`
		Size    int         `json:"size,string" enum:"3,5"`
		Comment string      `json:"comment" description:"A string that holds one JSON word"`
	}
	var got []order
	save := agent.Func("save", "save an order", func(_ agent.RunContext[agent.NoDeps], in order) (string, error) {
		got = append(got, in)
		return "saved", nil
	})
	em := agenttest.NewToolCallEmulator(agenttest.EmulatorConfig{})
	a := must.Get(agent.New(agent.Config{Provider: em, Tools: types.NewToolRegistry(save)}))
	text, err := agent.CollectText(a.Invoke(context.Background(), []types.Message{types.UserMsg(types.Text("go"))}))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("the tool ran %d times, want 1; answer %q", len(got), text)
	}
	units := uint8(1)
	want := order{ID: 1, Units: &units, Price: 1.5, Paid: true, Note: "sample note", Number: "1.5", Size: 3, Comment: "sample comment"}
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("decoded input = %+v, want %+v", got[0], want)
	}
}

func TestFakeArgumentsAreSchemaValidAndDeterministic(t *testing.T) {
	schemas := []types.ParameterSchema{
		types.SchemaFrom[searchInput](),
		{Type: types.SchemaObject, Required: []string{"undeclared"}},
		{Type: types.SchemaObject, Properties: map[string]types.PropertyDef{
			"level":  {Type: types.SchemaInteger, Enum: []string{"3", "5"}},
			"ratio":  {Type: types.SchemaNumber, Default: 0.25},
			"flag":   {Type: types.SchemaBoolean, Nullable: true},
			"matrix": {Type: types.SchemaArray, Items: &types.PropertyDef{Type: types.SchemaArray, Items: &types.PropertyDef{Type: types.SchemaInteger}}},
			"nested": {Type: types.SchemaObject, Required: []string{"id"}, Properties: map[string]types.PropertyDef{"id": {Type: types.SchemaString}}},
		}},
	}
	for i, s := range schemas {
		for _, all := range []bool{true, false} {
			args := agenttest.FakeArguments(s, all)
			if err := types.ValidateToolArgs(s, args); err != nil {
				t.Errorf("schema %d (all=%v): %v; args %v", i, all, err, args)
			}
			if again := agenttest.FakeArguments(s, all); !reflect.DeepEqual(args, again) {
				t.Errorf("schema %d: not deterministic: %v vs %v", i, args, again)
			}
			if _, err := json.Marshal(args); err != nil {
				t.Errorf("schema %d: %v", i, err)
			}
		}
	}
	args := agenttest.FakeArguments(schemas[2], true)
	if args["level"] != float64(3) || args["ratio"] != 0.25 || args["flag"] != true {
		t.Fatalf("args = %v", args)
	}
	if got := agenttest.FakeArguments(schemas[1], false); got["undeclared"] == nil {
		t.Fatalf("an undeclared required property was left out: %v", got)
	}
}
