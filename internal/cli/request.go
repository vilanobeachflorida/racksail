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

	"github.com/vilanobeachflorida/racksail/internal/store"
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
		return Error("cli.request.no_file", "command", "racksail "+strings.Join(CommandPath(oc.op), " "), "type", oc.op.FileType)
	case "-":
		req.File, req.fileName = cmd.InOrStdin(), Say("cli.request.standard_input")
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
			return Error("cli.request.folder", "file", name)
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
// --set say on top, and for a new resource that belongs to itself, its
// own scope.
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
			return nil, Error("cli.request.not_object", "file", name)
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
			return nil, Error("cli.request.secret_flag", "flag", f.flag)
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
			return nil, Error("cli.request.set_syntax", "value", strconv.Quote(s))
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
			return nil, Error("cli.request.set_file_syntax", "value", strconv.Quote(s))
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
	if oc.self {
		ownScope(doc, oc.kind)
	}
	return doc, nil
}

// ownScope gives a new resource of a kind whose resources own themselves,
// as an account belongs to itself, its own ID as its scope when the
// request names none: the ID the request gives, or a new one, as the
// panel's forms do.
func ownScope(body map[string]any, kind *store.KindInfo) {
	if _, named := body["scope"]; named {
		return
	}
	id, ok := body["id"].(string)
	switch {
	case body["id"] != nil && !ok:
		// Not an ID, which the panel says.
		return
	case id == "":
		id = string(store.NewID(kind.Prefix))
		body["id"] = id
	}
	body["scope"] = map[string]any{"level": string(kind.Scope), "id": id}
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
		return "", Error("cli.request.text_too_large", "file", name, "size", humanBytes(maxText))
	case !utf8.Valid(raw):
		return "", Error("cli.request.not_text", "file", name)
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
		return nil, Wrap(err, "cli.error.unexpected_answer", "server", c.Server)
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
		return "", Error("cli.request.password_flag", "flag", f.flag)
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
			return nil, Wrap(err, "cli.error.reading", "file", name)
		}
		return v, nil
	}
	var v any
	if err := yaml.Unmarshal(raw, &v); err != nil {
		return nil, Wrap(err, "cli.error.reading", "file", name)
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
				return nil, Error("cli.path.no_open", "part", strconv.Quote(part))
			}
			n, err := strconv.Atoi(name[open+1 : len(name)-1])
			if err != nil || n < 0 || n > 10000 {
				return nil, Error("cli.path.bad_index", "index", strconv.Quote(name[open:]))
			}
			indexes = append([]int{n}, indexes...)
			name = name[:open]
		}
		if name == "" {
			return nil, Error("cli.path.no_field", "path", strconv.Quote(p))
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
			return nil, Error("cli.path.not_list", "index", strconv.Itoa(s.index))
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
		return nil, Error("cli.path.not_object", "key", s.key)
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
	if req.Body == nil && req.File != nil {
		what := req.FileType
		if req.FileSize > 0 {
			what += ", " + humanBytes(req.FileSize)
		}
		fmt.Fprintln(w, Say("cli.request.would_send_file", "method", req.Method, "url", u, "file", req.fileName, "what", what))
		return nil
	}
	if req.Body == nil {
		fmt.Fprintln(w, Say("cli.request.would_send", "method", req.Method, "url", u))
		return nil
	}
	fmt.Fprintln(w, Say("cli.request.would_send_body", "method", req.Method, "url", u))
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
