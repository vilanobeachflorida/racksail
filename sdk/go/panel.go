package addon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Environment systemd starts an add-on with.
const (
	// EnvPanelSocket names the socket of the panel's gateway.
	EnvPanelSocket = "RACKSAIL_PANEL_SOCKET"
	// EnvCredentials is the directory holding the add-on's token, as
	// "token".
	EnvCredentials = "CREDENTIALS_DIRECTORY"
	// EnvAddon is the add-on's own name on the server.
	EnvAddon = "RACKSAIL_ADDON"
)

// ErrNoPanel says the environment names no panel to call, as when the
// add-on runs by hand.
var ErrNoPanel = errors.New("the environment names no panel socket; systemd sets " + EnvPanelSocket + " for add-ons it starts")

// maxAnswer bounds what the panel answers one call with.
const maxAnswer = 32 << 20

// Panel calls the panel's API as the add-on, over the gateway's socket and
// with the add-on's own token. The panel holds every call to the add-on's
// permissions: answers carry only what it may read, and changes go through
// the change pipeline, with their previews, rules and hooks.
type Panel struct {
	socket string
	token  string
	http   *http.Client

	mu    sync.Mutex
	paths map[string]string
}

// Connect returns a client of the panel from the environment systemd
// starts the add-on with.
func Connect() (*Panel, error) {
	socket := os.Getenv(EnvPanelSocket)
	if socket == "" {
		return nil, ErrNoPanel
	}
	dir := os.Getenv(EnvCredentials)
	if dir == "" {
		return nil, fmt.Errorf("the environment names no credentials directory, where systemd puts the add-on's token")
	}
	token, err := os.ReadFile(filepath.Join(dir, "token"))
	if err != nil {
		return nil, fmt.Errorf("reading the add-on's token: %w", err)
	}
	return NewPanel(socket, strings.TrimSpace(string(token))), nil
}

// NewPanel returns a client of the panel's gateway at socket, with token.
func NewPanel(socket, token string) *Panel {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns:    4,
		IdleConnTimeout: time.Minute,
	}
	return &Panel{socket: socket, token: token, http: &http.Client{Transport: transport, Timeout: 2 * time.Minute}, paths: map[string]string{}}
}

// APIError is a problem the panel answered with.
type APIError struct {
	Status  int
	Problem Problem
}

func (e *APIError) Error() string {
	if e.Problem.Detail != "" {
		return fmt.Sprintf("the panel answered %d (%s): %s", e.Status, e.Problem.Code, e.Problem.Detail)
	}
	return fmt.Sprintf("the panel answered %d", e.Status)
}

// IsCode reports whether err is a problem the panel answered with code,
// such as core.not_found.
func IsCode(err error, code string) bool {
	var e *APIError
	return errors.As(err, &e) && e.Problem.Code == code
}

// Do calls the panel: method on path, such as /api/v1/core/webhooks, with
// in as the JSON body when it isn't nil, decoding a JSON answer into out
// when it isn't nil. header adds headers to the request.
func (p *Panel) Do(ctx context.Context, method, path string, in, out any, header http.Header) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://panel"+path, body)
	if err != nil {
		return err
	}
	for k, v := range header {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.token)
	resp, err := p.http.Do(req)
	if err != nil {
		return fmt.Errorf("calling the panel: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return fmt.Errorf("reading the panel's answer: %w", err)
	}
	if len(data) > maxAnswer {
		return fmt.Errorf("the panel answered with more than %d bytes", maxAnswer)
	}
	if resp.StatusCode >= 300 {
		e := &APIError{Status: resp.StatusCode}
		json.Unmarshal(data, &e.Problem)
		return e
	}
	if out == nil || len(data) == 0 {
		return nil
	}
	if raw, ok := out.(*[]byte); ok {
		*raw = data
		return nil
	}
	return json.Unmarshal(data, out)
}

// Resource is a resource as the panel answers with it, with only what the
// add-on may read of it.
type Resource struct {
	ID         string            `json:"id"`
	Kind       string            `json:"kind"`
	Scope      Scope             `json:"scope"`
	Server     string            `json:"server,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	Generation int64             `json:"generation"`
	Revision   int64             `json:"revision"`
	Spec       json.RawMessage   `json:"spec"`
	Status     json.RawMessage   `json:"status,omitempty"`
	CreatedAt  time.Time         `json:"createdAt"`
	UpdatedAt  time.Time         `json:"updatedAt"`
	DeletedAt  *time.Time        `json:"deletedAt,omitempty"`
}

// DecodeSpec decodes the resource's settings into v.
func (r *Resource) DecodeSpec(v any) error {
	if len(r.Spec) == 0 {
		return json.Unmarshal([]byte("{}"), v)
	}
	return json.Unmarshal(r.Spec, v)
}

// ResourceList is a page of resources.
type ResourceList struct {
	Items []Resource `json:"items"`
	// Next is the cursor of the next page; empty on the last one.
	Next string `json:"next,omitempty"`
}

// ListOptions narrow a list of resources.
type ListOptions struct {
	// Scope is the owner, as server, reseller:<id> or account:<id>.
	Scope string
	// Labels are label selectors, such as env=prod.
	Labels []string
	// Phase is the phase resources are in, such as Ready.
	Phase string
	// Query is text the resources' indexed fields contain.
	Query  string
	Sort   string
	Cursor string
	Limit  int
}

// kindPath finds where a kind's operations are, which the panel says in
// its description of the kind.
func (p *Panel) kindPath(ctx context.Context, kind string) (string, error) {
	p.mu.Lock()
	path, ok := p.paths[kind]
	p.mu.Unlock()
	if ok {
		return path, nil
	}
	var desc struct {
		Path string `json:"path"`
	}
	if err := p.Do(ctx, http.MethodGet, "/api/v1/kinds/"+url.PathEscape(kind), nil, &desc, nil); err != nil {
		return "", err
	}
	if desc.Path == "" {
		return "", fmt.Errorf("the panel doesn't say where the operations of %s are", kind)
	}
	p.mu.Lock()
	p.paths[kind] = desc.Path
	p.mu.Unlock()
	return desc.Path, nil
}

// List lists a page of a kind's resources the add-on may read.
func (p *Panel) List(ctx context.Context, kind string, opts ListOptions) (*ResourceList, error) {
	path, err := p.kindPath(ctx, kind)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	for k, v := range map[string]string{"scope": opts.Scope, "phase": opts.Phase, "q": opts.Query, "sort": opts.Sort, "cursor": opts.Cursor} {
		if v != "" {
			q.Set(k, v)
		}
	}
	for _, l := range opts.Labels {
		q.Add("label", l)
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out ResourceList
	if err := p.Do(ctx, http.MethodGet, path, nil, &out, nil); err != nil {
		return nil, err
	}
	return &out, nil
}

// All lists every resource of a kind the add-on may read, page by page.
func (p *Panel) All(ctx context.Context, kind string, opts ListOptions) ([]Resource, error) {
	var out []Resource
	for {
		page, err := p.List(ctx, kind, opts)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if page.Next == "" {
			return out, nil
		}
		opts.Cursor = page.Next
	}
}

// Get reads one resource of a kind.
func (p *Panel) Get(ctx context.Context, kind, id string) (*Resource, error) {
	path, err := p.kindPath(ctx, kind)
	if err != nil {
		return nil, err
	}
	var out Resource
	if err := p.Do(ctx, http.MethodGet, path+"/"+url.PathEscape(id), nil, &out, nil); err != nil {
		return nil, err
	}
	return &out, nil
}

// Resource reads any resource by its ID.
func (p *Panel) Resource(ctx context.Context, id string) (*Resource, error) {
	var out Resource
	if err := p.Do(ctx, http.MethodGet, "/api/v1/resources/"+url.PathEscape(id), nil, &out, nil); err != nil {
		return nil, err
	}
	return &out, nil
}

// Change says how a change is made.
type Change struct {
	// DryRun plans the change and returns its change set without applying
	// it.
	DryRun bool
	// IdempotencyKey makes a retry with the same key return the first
	// change set instead of applying the change again.
	IdempotencyKey string
}

func (c Change) apply(path string) (string, http.Header) {
	h := http.Header{}
	if c.IdempotencyKey != "" {
		h.Set("Idempotency-Key", c.IdempotencyKey)
	}
	if c.DryRun {
		path += "?dryRun=true"
	}
	return path, h
}

// NewResource is a resource to create.
type NewResource struct {
	// ID is chosen up front, with the kind's prefix; the panel makes one
	// when it's empty.
	ID     string            `json:"id,omitempty"`
	Spec   any               `json:"spec"`
	Labels map[string]string `json:"labels,omitempty"`
	// Secrets are values for the kind's secret fields, by field path.
	Secrets map[string]string `json:"secrets,omitempty"`
	Server  string            `json:"server,omitempty"`
}

// Create creates a resource of a kind, through the change pipeline.
func (p *Panel) Create(ctx context.Context, kind string, r NewResource, c Change) (*ChangeSet, error) {
	path, err := p.kindPath(ctx, kind)
	if err != nil {
		return nil, err
	}
	path, h := c.apply(path)
	var out ChangeSet
	if err := p.Do(ctx, http.MethodPost, path, r, &out, h); err != nil {
		return nil, err
	}
	return &out, nil
}

// Update is new settings for a resource.
type Update struct {
	// Spec replaces the settings whole.
	Spec   any               `json:"spec"`
	Labels map[string]string `json:"labels,omitempty"`
	// Revision is the revision the settings were read at; the update fails
	// with a conflict when someone changed them since.
	Revision int64             `json:"revision,omitempty"`
	Secrets  map[string]string `json:"secrets,omitempty"`
}

// Update changes a resource's settings, through the change pipeline.
func (p *Panel) Update(ctx context.Context, kind, id string, u Update, c Change) (*ChangeSet, error) {
	path, err := p.kindPath(ctx, kind)
	if err != nil {
		return nil, err
	}
	path, h := c.apply(path + "/" + url.PathEscape(id))
	var out ChangeSet
	if err := p.Do(ctx, http.MethodPut, path, u, &out, h); err != nil {
		return nil, err
	}
	return &out, nil
}

// Delete deletes a resource, through the change pipeline.
func (p *Panel) Delete(ctx context.Context, kind, id string, c Change) (*ChangeSet, error) {
	path, err := p.kindPath(ctx, kind)
	if err != nil {
		return nil, err
	}
	path, h := c.apply(path + "/" + url.PathEscape(id))
	var out ChangeSet
	if err := p.Do(ctx, http.MethodDelete, path, nil, &out, h); err != nil {
		return nil, err
	}
	return &out, nil
}

// Action runs one of a resource's actions with input, which may be nil,
// through the change pipeline.
func (p *Panel) Action(ctx context.Context, kind, id, action string, input any, c Change) (*ChangeSet, error) {
	path, err := p.kindPath(ctx, kind)
	if err != nil {
		return nil, err
	}
	path, h := c.apply(path + "/" + url.PathEscape(id) + "/actions/" + url.PathEscape(action))
	if input == nil {
		input = struct{}{}
	}
	var out ChangeSet
	if err := p.Do(ctx, http.MethodPost, path, input, &out, h); err != nil {
		return nil, err
	}
	return &out, nil
}

// Secret reads the value of a secret a resource's secret field refers to,
// which only an add-on allowed to read secrets may, and only of resources
// it may read.
func (p *Panel) Secret(ctx context.Context, ref string) (string, error) {
	var out struct {
		Value string `json:"value"`
	}
	if err := p.Do(ctx, http.MethodGet, "/secrets/"+url.PathEscape(ref), nil, &out, nil); err != nil {
		return "", err
	}
	return out.Value, nil
}
