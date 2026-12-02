package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"
	"golang.org/x/term"
)

// request makes the request for an operation from the command's arguments
// and flags.
func (oc *opCommand) request(ctx context.Context, c *Client, cmd *cobra.Command, args []string) (Request, error) {
	op := oc.op
	path := op.Path
	for i, p := range op.PathParams() {
		path = strings.Replace(path, "{"+p.Name+"}", url.PathEscape(args[i]), 1)
	}
	req := Request{Method: op.Method, Path: path, Query: url.Values{}, Header: http.Header{}}
	if op.DryRun && oc.opts.DryRun {
		req.Query.Set("dryRun", "true")
	}
	for _, f := range oc.flags.fields {
		if f.in == "body" || !f.given(cmd) {
			continue
		}
		v, err := f.json(oc.doc, cmd.InOrStdin())
		if err != nil {
			return req, err
		}
		values, ok := v.([]any)
		if !ok {
			values = []any{v}
		}
		for _, item := range values {
			if f.in == "header" {
				req.Header.Add(f.path[0], fmt.Sprint(item))
			} else {
				req.Query.Add(f.path[0], fmt.Sprint(item))
			}
		}
	}
	switch {
	case op.Body != nil:
		body, err := oc.body(ctx, c, cmd, &req)
		if err != nil {
			return req, err
		}
		req.Body = body
	case op.FileType != "":
		if err := oc.file(cmd, &req); err != nil {
			return req, err
		}
	}
	if _, media := op.Success(); media != "" && media != "application/json" {
		req.Accept = media
	}
	return req, nil
}

// file makes a body that is a file: the one --file names, or standard
// input for -, sent as it is.
func (oc *opCommand) file(cmd *cobra.Command, req *Request) error {
	name := oc.in.file.String()
	switch name {
	case "":
		return fmt.Errorf("racksail %s sends a file, as %s: name it with --file, or read it from standard input with --file -",
			strings.Join(CommandPath(oc.op), " "), oc.op.FileType)
	case "-":
		req.File, req.fileName = cmd.InOrStdin(), "standard input"
	default:
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		oc.opened = f
		info, err := f.Stat()
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			return fmt.Errorf("--file %s is a folder, not a file", name)
		case info.Mode().IsRegular():
			req.FileSize = info.Size()
		}
		// A pipe, such as <(zip -r - site), goes with no length up front.
		req.File, req.fileName = f, name
	}
	req.FileType = oc.op.FileType
	return nil
}

// body makes the request body: what --file holds, or for a change to
// something that already exists, what it is now; then what the flags and
// --set say on top.
func (oc *opCommand) body(ctx context.Context, c *Client, cmd *cobra.Command, req *Request) (map[string]any, error) {
	doc := map[string]any{}
	switch {
	case oc.in.file.String() != "":
		name := oc.in.file.String()
		v, err := readDocument(name, cmd.InOrStdin())
		if err != nil {
			return nil, err
		}
		m, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s doesn't hold an object", name)
		}
		doc = m
	case oc.current != nil && !oc.in.replace:
		current, err := oc.currentBody(ctx, c, req.Path)
		if err != nil {
			return nil, err
		}
		doc = current
	}
	for _, f := range oc.flags.fields {
		if f.in != "body" || !f.given(cmd) {
			continue
		}
		v, err := f.json(oc.doc, cmd.InOrStdin())
		if err != nil {
			return nil, err
		}
		switch text := fmt.Sprint(v); {
		case f.secret && text == "":
			// Clearing a secret writes nothing secret.
		case f.password:
			if v, err = readPassword(cmd, f); err != nil {
				return nil, err
			}
		case f.secret && writtenOut(text):
			return nil, fmt.Errorf("--%s takes @file to read it from a file, or - to read it from standard input, so it stays out of the shell's history", f.flag)
		case f.secret:
			if v, err = readSecret(text, cmd.InOrStdin()); err != nil {
				return nil, fmt.Errorf("--%s: %w", f.flag, err)
			}
		}
		where := f.path
		if f.secret {
			// Secret fields' values go apart from the settings.
			where = []string{"secrets", strings.Join(f.path[1:], ".")}
		}
		set := make([]step, len(where))
		for i, p := range where {
			set[i] = step{key: p}
		}
		if _, err := setAt(doc, set, v); err != nil {
			return nil, fmt.Errorf("--%s: %w", f.flag, err)
		}
	}
	for _, s := range oc.in.sets.values {
		where, value, ok := strings.Cut(s, "=")
		if !ok || where == "" {
			return nil, fmt.Errorf("--set takes path=value, such as spec.limits.cpu=200, not %q", s)
		}
		steps, err := parsePath(where)
		if err != nil {
			return nil, fmt.Errorf("--set %s: %w", where, err)
		}
		if _, err := setAt(doc, steps, looseJSON(value)); err != nil {
			return nil, fmt.Errorf("--set %s: %w", where, err)
		}
	}
	for _, s := range oc.in.setFiles.values {
		where, name, ok := strings.Cut(s, "=")
		if !ok || where == "" || name == "" {
			return nil, fmt.Errorf("--set-file takes path=file, such as yaml=workflow.yaml, not %q", s)
		}
		steps, err := parsePath(where)
		if err != nil {
			return nil, fmt.Errorf("--set-file %s: %w", where, err)
		}
		text, err := readText(name, cmd.InOrStdin())
		if err != nil {
			return nil, fmt.Errorf("--set-file %s: %w", where, err)
		}
		if _, err := setAt(doc, steps, text); err != nil {
			return nil, fmt.Errorf("--set-file %s: %w", where, err)
		}
	}
	return doc, nil
}

// maxText bounds what --set-file reads into one field.
const maxText = 16 << 20

// readText reads a file whole, or standard input for -, as the text a
// field takes, such as a workflow's YAML, kept as it is.
func readText(name string, stdin io.Reader) (string, error) {
	r := stdin
	if name != "-" {
		f, err := os.Open(name)
		if err != nil {
			return "", err
		}
		defer f.Close()
		r = f
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxText+1))
	switch {
	case err != nil:
		return "", err
	case len(raw) > maxText:
		return "", fmt.Errorf("%s is larger than the %s a field may take", name, humanBytes(maxText))
	case !utf8.Valid(raw):
		return "", fmt.Errorf("%s isn't text; a file to send as it is goes with --file to a command that takes one", name)
	}
	return string(raw), nil
}

// currentBody reads what an update starts from: the fields of the thing as
// it is now that the update takes, its revision among them, so a change
// someone else made in between makes the update fail instead of being
// lost.
func (oc *opCommand) currentBody(ctx context.Context, c *Client, path string) (map[string]any, error) {
	resp, err := c.Do(ctx, Request{Method: http.MethodGet, Path: path})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var current map[string]any
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxAnswer))
	dec.UseNumber()
	if err := dec.Decode(&current); err != nil {
		return nil, fmt.Errorf("unexpected answer from %s: %w", c.Server, err)
	}
	body := oc.doc.Resolve(oc.op.Body)
	out := map[string]any{}
	for k, v := range current {
		if body == nil || body.Properties[k] != nil {
			out[k] = v
		}
	}
	return out, nil
}

// readPassword reads what a password field is given: from a file for
// @path, and for - by asking for it without showing it on a terminal, or
// from standard input otherwise. A password on the command line itself is
// refused, since shells keep it in their history and the process list
// shows it to everyone on the machine.
func readPassword(cmd *cobra.Command, f *field) (string, error) {
	given := f.value.String()
	switch {
	case strings.HasPrefix(given, "@"):
		return readSecret(given, cmd.InOrStdin())
	case given != "-":
		return "", fmt.Errorf("--%s takes - to type it or read it from standard input, or @file to read it from a file, so it stays out of the shell's history", f.flag)
	}
	if in, ok := cmd.InOrStdin().(*os.File); ok && term.IsTerminal(int(in.Fd())) {
		fmt.Fprintf(cmd.ErrOrStderr(), "%s: ", strings.ReplaceAll(f.flag, "-", " "))
		raw, err := term.ReadPassword(int(in.Fd()))
		fmt.Fprintln(cmd.ErrOrStderr())
		return string(raw), err
	}
	return readSecret("-", cmd.InOrStdin())
}

// readDocument reads JSON or YAML from a file, or from standard input
// for -.
func readDocument(name string, stdin io.Reader) (any, error) {
	var raw []byte
	var err error
	if name == "-" {
		raw, err = io.ReadAll(io.LimitReader(stdin, maxAnswer))
	} else {
		raw, err = os.ReadFile(name)
	}
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, fmt.Errorf("reading %s: %w", name, err)
		}
		return v, nil
	}
	var v any
	if err := yaml.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("reading %s: %w", name, err)
	}
	return v, nil
}

// step is one step of a path into a document: a field or a list index.
type step struct {
	key     string
	index   int
	isIndex bool
}

// parsePath reads a path such as spec.domains[0].name.
func parsePath(p string) ([]step, error) {
	var steps []step
	for _, part := range strings.Split(p, ".") {
		name := part
		var indexes []int
		for strings.HasSuffix(name, "]") {
			open := strings.LastIndex(name, "[")
			if open < 0 {
				return nil, fmt.Errorf("%q has a ] without a [", part)
			}
			n, err := strconv.Atoi(name[open+1 : len(name)-1])
			if err != nil || n < 0 || n > 10000 {
				return nil, fmt.Errorf("%q isn't a list index", name[open:])
			}
			indexes = append([]int{n}, indexes...)
			name = name[:open]
		}
		if name == "" {
			return nil, fmt.Errorf("%q names no field", p)
		}
		steps = append(steps, step{key: name})
		for _, n := range indexes {
			steps = append(steps, step{index: n, isIndex: true})
		}
	}
	return steps, nil
}

// setAt puts v at the path in a document made of maps and lists, adding
// what's missing on the way, and returns the container.
func setAt(container any, steps []step, v any) (any, error) {
	if len(steps) == 0 {
		return v, nil
	}
	s := steps[0]
	if s.isIndex {
		list, ok := container.([]any)
		if container != nil && !ok {
			return nil, fmt.Errorf("[%d] is inside something that isn't a list", s.index)
		}
		for len(list) <= s.index {
			list = append(list, nil)
		}
		child, err := setAt(list[s.index], steps[1:], v)
		if err != nil {
			return nil, err
		}
		list[s.index] = child
		return list, nil
	}
	m, ok := container.(map[string]any)
	if container != nil && !ok {
		return nil, fmt.Errorf("%s is inside something that isn't an object", s.key)
	}
	if m == nil {
		m = map[string]any{}
	}
	child, err := setAt(m[s.key], steps[1:], v)
	if err != nil {
		return nil, err
	}
	m[s.key] = child
	return m, nil
}

// describeRequest writes the request a command would send, with secrets
// hidden, for --dry-run on operations the panel can't preview.
func describeRequest(w io.Writer, c *Client, req Request) error {
	u := c.Server + req.Path
	if len(req.Query) > 0 {
		u += "?" + req.Query.Encode()
	}
	fmt.Fprintf(w, "This would send %s %s", req.Method, u)
	if req.Body == nil && req.File != nil {
		what := req.FileType
		if req.FileSize > 0 {
			what += ", " + humanBytes(req.FileSize)
		}
		fmt.Fprintf(w, " with %s as its body (%s), and nothing was sent.\n", req.fileName, what)
		return nil
	}
	if req.Body == nil {
		fmt.Fprintln(w, ", and nothing was sent.")
		return nil
	}
	fmt.Fprintln(w, " with this body, and nothing was sent:")
	raw, err := json.MarshalIndent(hideSecrets(req.Body, ""), "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", raw)
	return err
}

// hideSecrets replaces the values of fields that hold secrets.
func hideSecrets(v any, key string) any {
	lower := strings.ToLower(key)
	secret := lower == "secrets" || strings.Contains(lower, "password") || strings.Contains(lower, "secret") || lower == "token"
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			if secret {
				out[k] = "(hidden)"
				continue
			}
			out[k] = hideSecrets(item, k)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = hideSecrets(item, key)
		}
		return out
	case string:
		if secret && t != "" {
			return "(hidden)"
		}
	}
	return v
}
