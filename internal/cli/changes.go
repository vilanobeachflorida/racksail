package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// changeSet is what the preview needs of a change set.
type changeSet struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Changes []change `json:"changes"`
	Effects []struct {
		Type          string `json:"type"`
		Action        string `json:"action"`
		Target        string `json:"target"`
		Detail        string `json:"detail"`
		DownloadBytes int64  `json:"downloadBytes"`
		Destructive   bool   `json:"destructive"`
		Contributor   string `json:"contributor"`
	} `json:"effects"`
	Contributions []struct {
		Source  source `json:"source"`
		Summary string `json:"summary"`
		Changes []int  `json:"changes"`
		Effects []int  `json:"effects"`
	} `json:"contributions"`
	Conflicts []struct {
		Resource string   `json:"resource"`
		Path     string   `json:"path"`
		Sources  []source `json:"sources"`
		Message  string   `json:"message"`
	} `json:"conflicts"`
	Risk     string `json:"risk"`
	Estimate struct {
		DownloadBytes int64 `json:"downloadBytes"`
		DiskBytes     int64 `json:"diskBytes"`
		MemoryBytes   int64 `json:"memoryBytes"`
	} `json:"estimate"`
	Snapshot bool   `json:"snapshot"`
	DryRun   bool   `json:"dryRun"`
	State    string `json:"state"`
	Job      string `json:"job"`
	UndoOf   string `json:"undoOf"`
	Error    string `json:"error"`
}

// change is one change of a change set.
type change struct {
	Op     string `json:"op"`
	Action string `json:"action"`
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Diff   []struct {
		Path      string          `json:"path"`
		Op        string          `json:"op"`
		Before    json.RawMessage `json:"before"`
		After     json.RawMessage `json:"after"`
		Sensitive bool            `json:"sensitive"`
	} `json:"diff"`
	Input  json.RawMessage `json:"input"`
	Source source          `json:"source"`
	Output json.RawMessage `json:"output"`
}

type source struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Hook  string `json:"hook"`
	Label string `json:"label"`
}

func (s source) String() string {
	name := s.Type
	if s.Name != "" {
		name += " " + s.Name
	}
	// People know a contributor by its label, such as an add-on's name.
	if s.Label != "" {
		name = s.Label
	}
	if s.Hook != "" {
		name = Say("cli.change_set.through", "source", name, "hook", s.Hook)
	}
	return name
}

// isChangeSet recognises a change set among answers.
func isChangeSet(v any) bool {
	o, ok := v.(*object)
	if !ok {
		return false
	}
	_, changes := o.get("changes").([]any)
	_, state := o.get("state").(string)
	_, risk := o.get("risk").(string)
	return changes && state && risk
}

// printChangeSet writes a change set for people: each change with what it
// changes, what happens on the server, what hooks and add-ons added, and
// what it costs.
func printChangeSet(w io.Writer, raw []byte) error {
	var cs changeSet
	if err := json.Unmarshal(raw, &cs); err != nil {
		return err
	}
	title := cs.Title
	if title == "" {
		title = Say("cli.change_set.title")
	}
	fmt.Fprintln(w, Say("cli.change_set.heading", "title", title, "risk", cs.Risk))
	for _, c := range cs.Changes {
		op := c.Op
		if op == "action" {
			op = c.Action
		}
		target := c.ID
		if target == "" {
			target = Say("cli.change_set.new")
		}
		fmt.Fprintf(w, "  %s %s %s", op, c.Kind, target)
		if c.Source.Type != "" && c.Source.Type != "request" {
			fmt.Fprint(w, "  "+Say("cli.change_set.added_by", "source", c.Source.String()))
		}
		fmt.Fprintln(w)
		for _, d := range c.Diff {
			fmt.Fprintf(w, "      %s %s\n", diffMark(d.Op), diffLine(d.Path, d.Op, d.Before, d.After, d.Sensitive))
		}
		if c.Op == "action" && len(c.Input) > 0 && string(c.Input) != "null" && string(c.Input) != "{}" {
			fmt.Fprintln(w, "      "+Say("cli.change_set.with", "input", compact(c.Input)))
		}
	}
	if len(cs.Effects) > 0 {
		fmt.Fprintln(w, Say("cli.change_set.on_server"))
		for _, e := range cs.Effects {
			line := strings.TrimSpace(e.Action + " " + e.Type + " " + e.Target)
			if e.Detail != "" {
				line += " " + e.Detail
			}
			if e.DownloadBytes > 0 {
				line += ", " + Say("cli.change_set.downloading", "size", humanBytes(e.DownloadBytes))
			}
			if e.Destructive {
				line += " " + Say("cli.change_set.removes_data")
			}
			if e.Contributor != "" {
				line += "  " + Say("cli.change_set.added_by", "source", e.Contributor)
			}
			fmt.Fprintf(w, "  %s\n", line)
		}
	}
	if len(cs.Contributions) > 0 {
		fmt.Fprintln(w, Say("cli.change_set.contributions"))
		for _, c := range cs.Contributions {
			fmt.Fprintf(w, "  %s: %s\n", c.Source, c.Summary)
		}
	}
	if len(cs.Conflicts) > 0 {
		fmt.Fprintln(w, Say("cli.change_set.conflicts"))
		for _, c := range cs.Conflicts {
			fmt.Fprintf(w, "  %s %s: %s\n", c.Resource, c.Path, c.Message)
		}
	}
	var costs []string
	if n := cs.Estimate.DownloadBytes; n > 0 {
		costs = append(costs, Say("cli.change_set.cost.download", "size", humanBytes(n)))
	}
	if n := cs.Estimate.DiskBytes; n > 0 {
		costs = append(costs, Say("cli.change_set.cost.disk", "size", humanBytes(n)))
	}
	if n := cs.Estimate.MemoryBytes; n > 0 {
		costs = append(costs, Say("cli.change_set.cost.memory", "size", humanBytes(n)))
	}
	if len(costs) > 0 {
		fmt.Fprintln(w, Say("cli.change_set.takes", "costs", strings.Join(costs, ", ")))
	}
	if cs.Snapshot {
		fmt.Fprintln(w, Say("cli.change_set.snapshot"))
	}
	switch {
	case cs.DryRun:
		fmt.Fprintln(w, Say("cli.change_set.preview"))
	case cs.Error != "":
		fmt.Fprintln(w, Say("cli.change_set.failed", "error", cs.Error))
	case cs.State == "applied":
		fmt.Fprintln(w, Say("cli.change_set.applied", "id", cs.ID))
	case cs.State == "undone":
		fmt.Fprintln(w, Say("cli.change_set.undone", "id", cs.ID))
	}
	return nil
}

func diffMark(op string) string {
	switch op {
	case "add":
		return "+"
	case "remove":
		return "-"
	}
	return "~"
}

func diffLine(path, op string, before, after json.RawMessage, sensitive bool) string {
	if sensitive {
		return path + ": " + Say("cli.change_set.secret")
	}
	switch op {
	case "add":
		return path + ": " + compact(after)
	case "remove":
		return path + ": " + compact(before)
	}
	return path + ": " + compact(before) + " → " + compact(after)
}

// compact writes JSON on one line, cut short when long.
func compact(raw json.RawMessage) string {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return string(raw)
	}
	text := b.String()
	if len([]rune(text)) > 100 {
		text = string([]rune(text)[:99]) + "…"
	}
	return text
}

// printOutputs writes what the actions of an applied change set returned.
func printOutputs(w io.Writer, raw []byte, format string) error {
	var cs changeSet
	if err := json.Unmarshal(raw, &cs); err != nil {
		return err
	}
	for _, c := range cs.Changes {
		if c.Op != "action" || len(c.Output) == 0 || string(c.Output) == "null" {
			continue
		}
		if format == "table" {
			fmt.Fprintln(w, Say("cli.change_set.returned", "action", c.Action))
			v, err := decodeOrdered(c.Output)
			if err != nil {
				return err
			}
			if err := printTable(w, v, nil, nil); err != nil {
				return err
			}
			continue
		}
		if err := writeJSON(w, c.Output); err != nil {
			return err
		}
	}
	return nil
}
