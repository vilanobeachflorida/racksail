package addon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
)

// KindHandler plans and applies the resources of a kind the add-on adds,
// as a module's reconciler does for its own kinds.
type KindHandler interface {
	// Plan returns the steps the agent runs for the resource, or for one of
	// its actions when call.Action is set, and what applying does besides.
	// It must change nothing, and the same call must always get the same
	// plan. For a resource being deleted, it removes what earlier plans
	// wrote.
	Plan(ctx context.Context, call *KindCall) (KindPlan, error)
	// Apply runs once the plan's steps have, with what they returned: it
	// does what the plan said it would besides, and returns the kind's own
	// status fields, or an action's output.
	Apply(ctx context.Context, call *KindCall) (KindApplied, error)
}

// DecodeSpec decodes the resource's settings into v.
func (c *KindCall) DecodeSpec(v any) error {
	raw := c.Resource.Spec
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	return json.Unmarshal(raw, v)
}

// DecodeInput decodes an action's input into v.
func (c *KindCall) DecodeInput(v any) error {
	if c.Action == nil {
		return fmt.Errorf("the call is about the resource's settings, not an action")
	}
	raw := c.Action.Input
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	return json.Unmarshal(raw, v)
}

// Path returns a path in the add-on's directory for kinds, from parts
// joined with slashes. Plans may only touch paths under it.
func (c *KindCall) Path(parts ...string) string {
	return path.Join(append([]string{c.Dir}, parts...)...)
}

// Output returns what the step of a plan at index i returned, decoded into
// v, for apply.
func (c *KindCall) Output(i int, v any) error {
	if i < 0 || i >= len(c.Results) {
		return fmt.Errorf("the plan has no step %d", i)
	}
	return json.Unmarshal(c.Results[i].Output, v)
}

// The agent operations a kind's plan may use, all of paths in the add-on's
// own directory.
const (
	OpWriteFile  = "WriteFile"
	OpEnsureDir  = "EnsureDir"
	OpRemovePath = "RemovePath"
	OpReadFile   = "ReadFile"
	OpStatPath   = "StatPath"
	OpListDir    = "ListDir"
)

// KindOps are the operations a kind's plan may use.
var KindOps = []string{OpWriteFile, OpEnsureDir, OpRemovePath, OpReadFile, OpStatPath, OpListDir}

func step(op, title string, input any) Step {
	raw, _ := json.Marshal(input)
	return Step{Op: op, Title: title, Input: raw}
}

// WriteFile is a step that writes a file with the permission bits mode,
// such as 0644.
func WriteFile(title, file string, content []byte, mode uint32) Step {
	return step(OpWriteFile, title, map[string]any{
		"path": file, "mode": fmt.Sprintf("%04o", mode), "content": base64.StdEncoding.EncodeToString(content),
	})
}

// EnsureDir is a step that makes a directory, and its parents with parents.
func EnsureDir(title, dir string, mode uint32, parents bool) Step {
	return step(OpEnsureDir, title, map[string]any{"path": dir, "mode": fmt.Sprintf("%04o", mode), "parents": parents})
}

// RemovePath is a step that removes a file, or a directory with everything
// in it when recursive.
func RemovePath(title, target string, recursive bool) Step {
	return step(OpRemovePath, title, map[string]any{"path": target, "recursive": recursive})
}

// ReadFile is a step that reads a file, whose contents apply finds in the
// step's output as FileContent.
func ReadFile(title, file string) Step {
	return step(OpReadFile, title, map[string]any{"path": file})
}

// StatPath is a step that says whether a path exists, as PathInfo.
func StatPath(title, target string) Step {
	return step(OpStatPath, title, map[string]any{"path": target})
}

// ListDir is a step that lists a directory, as DirListing.
func ListDir(title, dir string) Step {
	return step(OpListDir, title, map[string]any{"path": dir})
}

// FileContent is what a ReadFile step returns.
type FileContent struct {
	Content []byte `json:"content"`
}

// FileInfo describes a file, as StatPath and ListDir return it.
type FileInfo struct {
	Path    string `json:"path"`
	Mode    uint32 `json:"mode"`
	Owner   string `json:"owner"`
	Group   string `json:"group"`
	UID     int64  `json:"uid"`
	GID     int64  `json:"gid"`
	Size    int64  `json:"size"`
	ModTime string `json:"modTime"`
	Target  string `json:"target,omitempty"`
}

// PathInfo is what a StatPath step returns.
type PathInfo struct {
	Exists bool      `json:"exists"`
	Info   *FileInfo `json:"info,omitempty"`
}

// DirListing is what a ListDir step returns.
type DirListing struct {
	Entries []FileInfo `json:"entries"`
}

// CheckSteps reports the first step of a plan the panel would refuse: an
// operation kinds may not use, a path outside dir or not written in its
// cleaned form, or an owner for what it writes, which belongs to root.
func CheckSteps(dir string, steps []Step) error {
	root := strings.TrimSuffix(dir, "/")
	for i, s := range steps {
		if !slices.Contains(KindOps, s.Op) {
			return fmt.Errorf("step %d uses %s, which a kind's plan may not; it may use %s", i+1, s.Op, strings.Join(KindOps, ", "))
		}
		var in struct {
			Path  string          `json:"path"`
			Owner json.RawMessage `json:"owner"`
		}
		if err := json.Unmarshal(s.Input, &in); err != nil {
			return fmt.Errorf("step %d (%s): %v", i+1, s.Op, err)
		}
		if in.Path != path.Clean(in.Path) || (in.Path != dir && in.Path != root && !strings.HasPrefix(in.Path, root+"/")) {
			return fmt.Errorf("step %d (%s) reaches %q, outside %s", i+1, s.Op, in.Path, dir)
		}
		if owner := strings.TrimSpace(string(in.Owner)); owner != "" && owner != "null" && owner != "{}" {
			return fmt.Errorf("step %d (%s) gives %q an owner; what a kind's plan writes belongs to root", i+1, s.Op, in.Path)
		}
	}
	return nil
}
