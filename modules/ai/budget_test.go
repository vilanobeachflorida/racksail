package ai

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBudgetFor(t *testing.T) {
	for _, c := range []struct {
		context, prompt, answer int
	}{
		{0, 0, 0},
		{8192, 6144, 2048},
		{4096, 3072, 1024},
		{800, 544, 256},
		{65536, 65536 - defaultMaxTokens, defaultMaxTokens},
	} {
		if b := budgetFor(resolvedModel{Context: c.context}); b.prompt != c.prompt || b.answer != c.answer {
			t.Errorf("a context of %d = %+v", c.context, b)
		}
	}
}

func TestFitTools(t *testing.T) {
	schema := func(n int) json.RawMessage {
		return json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"` + strings.Repeat("x", n) + `"}}}`)
	}
	specs := []ToolSpec{
		{Name: "find_tools", Description: "Finds tools.", Schema: schema(10)},
		{Name: "big", Description: "Too big to fit even without descriptions.", Schema: json.RawMessage(`{"enum":["` + strings.Repeat("y", 3000) + `"]}`)},
		{Name: "wordy", Description: "Fits once its schema says less.", Schema: schema(1500)},
		{Name: "small", Description: "Fits.", Schema: schema(10)},
	}
	kept := fitTools(specs, 300)
	var names []string
	for _, s := range kept {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "find_tools,wordy,small" {
		t.Fatalf("kept %v", names)
	}
	if strings.Contains(string(kept[1].Schema), "description") || !strings.Contains(string(kept[1].Schema), `"name"`) {
		t.Errorf("the wordy tool's schema = %s", kept[1].Schema)
	}
	offered := offeredIn([]Tool{{Name: "big"}, {Name: "small"}, {Name: "wordy"}}, kept)
	if len(offered) != 2 || offered[0].Name != "small" || offered[1].Name != "wordy" {
		t.Errorf("offered = %+v", offered)
	}
}

func TestCompactSchema(t *testing.T) {
	in := json.RawMessage(`{"type":"object","title":"Site","description":"A site.","properties":{
		"description":{"type":"string","description":"What it is","examples":["a shop"]},
		"tags":{"type":"array","items":{"type":"string","description":"A tag"}},
		"kind":{"anyOf":[{"type":"string","description":"By name"},{"type":"null"}]}},
		"required":["description"]}`)
	var got map[string]any
	if err := json.Unmarshal(compactSchema(in), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"type": "object", "properties": map[string]any{
		"description": map[string]any{"type": "string"},
		"tags":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"kind":        map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}},
	}, "required": []any{"description"}}
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Errorf("compacted = %s\nwant %s", g, w)
	}
}

func TestFitHistory(t *testing.T) {
	data := func(n int) string {
		return wrapData("tool listCoreAccounts answered 200", strings.Repeat("account row\n", n))
	}
	exchange := func(q string, rows int) []ChatMessage {
		return []ChatMessage{
			{Role: RoleUser, Content: q},
			{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c_" + q, Name: "listCoreAccounts", Arguments: json.RawMessage(`{}`)}}},
			{Role: RoleTool, ToolCallID: "c_" + q, Name: "listCoreAccounts", Content: data(rows)},
			{Role: RoleAssistant, Content: "There are " + q + "."},
		}
	}
	var msgs []ChatMessage
	for _, q := range []string{"one", "two", "three"} {
		msgs = append(msgs, exchange(q, 200)...)
	}
	msgs = append(msgs, ChatMessage{Role: RoleUser, Content: "And now?"},
		ChatMessage{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c_now", Name: "listCoreAccounts", Arguments: json.RawMessage(`{}`)}}},
		ChatMessage{Role: RoleTool, ToolCallID: "c_now", Name: "listCoreAccounts", Content: data(200)})

	if got := fitHistory(msgs, historyTokens(msgs)); len(got) != len(msgs) || got[2].Content != msgs[2].Content {
		t.Error("a conversation that fits was changed")
	}

	// Earlier tools' answers go first.
	got := fitHistory(msgs, 1100)
	if len(got) != len(msgs) || got[2].Content != leftOut || got[10].Content != leftOut || got[14].Content != msgs[14].Content {
		t.Errorf("earlier results weren't left out: %d messages", len(got))
	}
	if historyTokens(got) > 1100 {
		t.Errorf("it takes %d tokens", historyTokens(got))
	}

	// Then the earliest exchanges, whole, from a message of the person's.
	got = fitHistory(msgs, 900)
	if got[0].Role != RoleUser || got[0].Content == "one" || historyTokens(got) > 900 {
		t.Errorf("the history starts with %+v and takes %d tokens", got[0], historyTokens(got))
	}
	if last := got[len(got)-1]; last.ToolCallID != "c_now" || last.Content != msgs[len(msgs)-1].Content {
		t.Errorf("this answer's result changed: %+v", last)
	}

	// Last, this answer's results are cut short, inside their markers.
	got = fitHistory(msgs, 200)
	last := got[len(got)-1]
	if got[0].Content != "And now?" || !strings.HasSuffix(last.Content, "\n</untrusted-data>") ||
		!strings.HasPrefix(last.Content, "<untrusted-data source=") || !strings.Contains(last.Content, "(cut short)") {
		t.Errorf("the history = %+v", got)
	}
	if historyTokens(got) > 200 {
		t.Errorf("it takes %d tokens", historyTokens(got))
	}
	for i, m := range got {
		if m.Role == RoleTool && got[i-1].Role != RoleAssistant && got[i-1].Role != RoleTool {
			t.Errorf("a result lost its call: %+v", got)
		}
	}
}
