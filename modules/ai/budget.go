package ai

import (
	"encoding/json"
	"slices"
	"strings"
)

// budget is how much of a model's context one request may take, in
// tokens: the prompt, and the answer after it. The local model keeps a
// small context, 8192 tokens unless its settings say otherwise, which the
// tools of one page alone can fill. A model whose context isn't known is
// left unbounded, as zero, and answers for its own.
type budget struct {
	prompt int
	answer int
}

func budgetFor(r resolvedModel) budget {
	if r.Context <= 0 {
		return budget{}
	}
	answer := min(max(r.Context/4, 256), defaultMaxTokens)
	return budget{prompt: r.Context - answer, answer: answer}
}

// tokens estimates how many tokens text of n bytes takes. JSON and logs
// take more than prose, so it counts high.
func tokens(n int) int { return n/3 + 1 }

func specTokens(s ToolSpec) int {
	return tokens(len(s.Name) + len(s.Description) + len(s.Schema))
}

// fitTools keeps the tools that fit in room tokens, in the order given,
// which puts the tools the model found and those of the page first. A
// tool whose schema doesn't fit gets one without its descriptions and
// examples; one that doesn't fit even so is left out, and find_tools
// still finds it.
func fitTools(specs []ToolSpec, room int) []ToolSpec {
	var out []ToolSpec
	for _, s := range specs {
		if n := specTokens(s); n <= room {
			out = append(out, s)
			room -= n
			continue
		}
		s.Schema = compactSchema(s.Schema)
		if n := specTokens(s); n <= room {
			out = append(out, s)
			room -= n
		}
	}
	return out
}

// pageFirst puts the tools the model found, then those of the kind on the
// page, before the page's other tools, for a context too small for all of
// them.
func pageFirst(offered []Tool, page *PageContext, enabled []string) []Tool {
	rank := func(t Tool) int {
		switch {
		case slices.Contains(enabled, t.Name):
			return 0
		case page != nil && page.Kind != "" && t.Kind == page.Kind:
			return 1
		}
		return 2
	}
	out := slices.Clone(offered)
	slices.SortStableFunc(out, func(a, b Tool) int { return rank(a) - rank(b) })
	return out
}

// offeredIn are the tools whose specs fitTools kept, so the model may call
// only what it was shown.
func offeredIn(offered []Tool, specs []ToolSpec) []Tool {
	var out []Tool
	for _, t := range offered {
		if slices.ContainsFunc(specs, func(s ToolSpec) bool { return s.Name == t.Name }) {
			out = append(out, t)
		}
	}
	return out
}

// compactSchema is a JSON schema without its descriptions, titles and
// examples: what a model needs to call a tool, in less of its context.
func compactSchema(raw json.RawMessage) json.RawMessage {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw
	}
	out, err := json.Marshal(compactValue(v))
	if err != nil {
		return raw
	}
	return out
}

func compactValue(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := make(map[string]any, len(m))
	for k, val := range m {
		switch k {
		case "description", "title", "examples", "example":
			continue
		case "properties", "patternProperties", "$defs", "definitions":
			// Their keys are names, which stay; their values are schemas.
			if props, ok := val.(map[string]any); ok {
				named := make(map[string]any, len(props))
				for name, s := range props {
					named[name] = compactValue(s)
				}
				out[k] = named
				continue
			}
		case "items", "additionalProperties", "not":
			out[k] = compactValue(val)
			continue
		case "anyOf", "oneOf", "allOf", "prefixItems":
			if list, ok := val.([]any); ok {
				schemas := make([]any, len(list))
				for i, s := range list {
					schemas[i] = compactValue(s)
				}
				out[k] = schemas
				continue
			}
		}
		out[k] = val
	}
	return out
}

// historyTokens estimates the tokens of a conversation's messages, with a
// few for each message's own framing.
func historyTokens(msgs []ChatMessage) int {
	n := 0
	for _, m := range msgs {
		n += 4 + tokens(len(m.Content))
		for _, c := range m.ToolCalls {
			n += tokens(len(c.Name) + len(c.Arguments))
		}
	}
	return n
}

// leftOut stands for what an earlier tool answered, once it no longer fits.
const leftOut = "(Left out to fit the model's context; call the tool again if it's needed.)"

// fitHistory makes a conversation fit in room tokens. It leaves out, in
// turn: what tools answered before the person's latest message, the
// earliest exchanges, a message of the person's and what followed it at a
// time, and then the ends of what this answer's tools returned. The
// person's latest message and the calls since stay, so every tool call
// keeps its result, as providers need.
func fitHistory(msgs []ChatMessage, room int) []ChatMessage {
	if historyTokens(msgs) <= room {
		return msgs
	}
	out := slices.Clone(msgs)
	latest := 0
	for i, m := range out {
		if m.Role == RoleUser {
			latest = i
		}
	}
	for i := 0; i < latest; i++ {
		if out[i].Role == RoleTool && len(out[i].Content) > len(leftOut) {
			out[i].Content = leftOut
		}
	}
	start := 0
	for start < latest && historyTokens(out[start:]) > room {
		start++
		for start < latest && out[start].Role != RoleUser {
			start++
		}
	}
	out = out[start:]
	latest -= start
	if historyTokens(out) <= room {
		return out
	}
	var results []int
	rest := room
	for i, m := range out {
		if m.Role == RoleTool && i > latest {
			results = append(results, i)
		} else {
			rest -= historyTokens(out[i : i+1])
		}
	}
	if len(results) == 0 {
		return out
	}
	// Each result keeps an equal share of what is left, in bytes, with room
	// for its framing and the note that says it was cut short.
	share := max((rest/len(results)-5)*3-16, 48)
	for _, i := range results {
		out[i].Content = cutResult(out[i].Content, share)
	}
	return out
}

// cutResult cuts what a tool returned to about n bytes inside its data
// markers, so that what was data still reads as data.
func cutResult(s string, n int) string {
	if len(s) <= n {
		return s
	}
	end := strings.LastIndex(s, "\n</untrusted-data>")
	open := strings.Index(s, ">\n")
	if !strings.HasPrefix(s, "<untrusted-data") || end < 0 || open < 0 || open > end {
		return truncate(s, n)
	}
	head, tail := s[:end], s[end:]
	return truncate(head, max(n-len(tail), open+2)) + tail
}
