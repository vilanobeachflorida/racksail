package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api/httpapi"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// maxFollowTail bounds the lines a follow sends before the new ones.
const maxFollowTail = 10000

// FollowContainerLogsInput names a container whose output to follow.
type FollowContainerLogsInput struct {
	Engine system.EngineRef `json:"engine" doc:"The engine the container runs in"`
	// Name is the container's.
	Name string `json:"name" doc:"The container"`
	// Tail and Since choose what comes before the new lines; with neither,
	// only lines written from now on come.
	Tail  int       `json:"tail,omitempty" doc:"How many of the last lines to send first"`
	Since time.Time `json:"since,omitzero" doc:"Send the lines written since then first"`
}

// Validate implements Input.
func (in FollowContainerLogsInput) Validate() error {
	if err := in.Engine.ValidateNamed(); err != nil {
		return err
	}
	if !system.ValidContainerName(in.Name) {
		return fmt.Errorf("container name %q", in.Name)
	}
	if in.Tail < 0 || in.Tail > maxFollowTail {
		return fmt.Errorf("a tail of %d lines; at most %d", in.Tail, maxFollowTail)
	}
	return nil
}

// ContainerLogFollower follows what containers write, through the
// engine's own follow rather than by asking again. The clients of the
// local agent and of agents on other servers implement it.
type ContainerLogFollower interface {
	// FollowContainerLogs calls fn with each line, until ctx ends, fn fails
	// or the container stops. A follow that ends with ctx returns nil.
	FollowContainerLogs(ctx context.Context, in FollowContainerLogsInput, fn func(system.LogLine) error) error
}

// engineFor fills in the user ID of an account's rootless engine, which
// callers name by user, as the operations on engines do: only an account's
// user has an engine the agent reaches, and what answers on its socket
// must say it runs rootless before a shell or its output is handed over.
func engineFor(ctx context.Context, env *Env, e system.EngineRef) (system.EngineRef, error) {
	e, err := system.ResolveEngine(ctx, env.System.Users, e)
	if err != nil || !e.Rootless() {
		return e, err
	}
	if _, err := env.System.Containers.Ping(ctx, e); err != nil {
		return e, err
	}
	return e, nil
}

// followLogs validates, runs and audits a follow.
func followLogs(ctx context.Context, env *Env, in FollowContainerLogsInput, fn func(system.LogLine) error) error {
	return runStream(ctx, env, "FollowContainerLogs", in, func() (bool, error) {
		e, err := engineFor(ctx, env, in.Engine)
		if err != nil {
			return false, err
		}
		err = env.System.Containers.FollowLogs(ctx, e, in.Name, system.LogOptions{Tail: in.Tail, Since: in.Since}, fn)
		if ctx.Err() != nil {
			// The caller went away, which is how most follows end.
			return false, nil
		}
		return false, err
	})
}

// FollowContainerLogs implements ContainerLogFollower.
func (l *Local) FollowContainerLogs(ctx context.Context, in FollowContainerLogsInput, fn func(system.LogLine) error) error {
	return followLogs(ctx, l.env(), in, fn)
}

// logRecord is one JSON line of a follow over HTTP: a line the container
// wrote, or, last, why the follow ended early.
type logRecord struct {
	Line    *system.LogLine  `json:"line,omitempty"`
	Problem *httpapi.Problem `json:"problem,omitempty"`
}

// registerLogStream adds following a container's output, documented with
// the other streams.
func (s *Server) registerLogStream() {
	doc := s.api.OpenAPI()
	schema := func(t reflect.Type) *huma.Schema { return doc.Components.Schemas.Schema(t, true, "") }
	doc.AddOperation(&huma.Operation{
		OperationID: "streamFollowContainerLogs", Method: http.MethodPost, Path: "/v1/streams/FollowContainerLogs",
		Summary: "Follow a container's output",
		Description: "Answers with what a container writes, one JSON object per line, as the engine's own follow sends it: " +
			"{\"line\": ...} for each line, and last {\"problem\": ...} when the follow ended early. The answer ends when the container stops.",
		Tags:        []string{"streams"},
		RequestBody: &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: schema(reflect.TypeFor[FollowContainerLogsInput]())}}},
		Responses: map[string]*huma.Response{
			"200":     {Description: "The lines as they come", Content: map[string]*huma.MediaType{"application/jsonl": {Schema: schema(reflect.TypeFor[logRecord]())}}},
			"default": {Description: "Error", Content: map[string]*huma.MediaType{"application/problem+json": {Schema: schema(reflect.TypeFor[problemDoc]())}}},
		},
	})
	s.mux.HandleFunc("POST /v1/streams/FollowContainerLogs", s.serveFollowLogs)
}

// serveFollowLogs sends a container's output as it comes. The answer
// starts at once, so a quiet container doesn't keep the caller waiting
// for its headers; what goes wrong after that is the last record.
func (s *Server) serveFollowLogs(w http.ResponseWriter, r *http.Request) {
	var in FollowContainerLogsInput
	if !decodeStreamInput(w, r, "FollowContainerLogs", &in) {
		return
	}
	env := s.env(r.Context(), false, "")
	if in.Validate() != nil {
		// Refused and audited before anything is followed.
		writeProblem(w, followLogs(r.Context(), env, in, nil))
		return
	}
	w.Header().Set("Content-Type", "application/jsonl")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	if rc.Flush() != nil {
		return
	}
	enc := json.NewEncoder(w)
	err := followLogs(r.Context(), env, in, func(l system.LogLine) error {
		if err := enc.Encode(logRecord{Line: &l}); err != nil {
			return err
		}
		return rc.Flush()
	})
	if err != nil && r.Context().Err() == nil {
		_ = enc.Encode(logRecord{Problem: httpapi.FromError(err)})
		_ = rc.Flush()
	}
}

// FollowContainerLogs implements ContainerLogFollower.
func (c *HTTPClient) FollowContainerLogs(ctx context.Context, in FollowContainerLogsInput, fn func(system.LogLine) error) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/streams/FollowContainerLogs", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return ErrUnreachable.Wrap(err, "reason", err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return problemError(req.URL.Path, resp.Status, data)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var rec logRecord
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			return ErrFailed.New("op", req.URL.Path, "reason", "the agent sent a line that isn't JSON")
		}
		switch {
		case rec.Problem != nil:
			raw, _ := json.Marshal(rec.Problem)
			return problemError(req.URL.Path, resp.Status, raw)
		case rec.Line != nil:
			if err := fn(*rec.Line); err != nil {
				return err
			}
		}
	}
	if err := sc.Err(); err != nil && ctx.Err() == nil {
		return ErrUnreachable.Wrap(err, "reason", err.Error())
	}
	return nil
}
