package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A command running in a container goes both ways, as a console does:
// what is typed goes to the command and what it writes comes back, as long
// as it runs. Over HTTP the agent takes the connection over once the
// command started (101 Switching Protocols) and both sides send frames: a
// type byte, the payload's length as four bytes, and the payload. The
// command's output comes in frames too, since it ends with how the
// command exited.
const (
	execInput  = 'i' // to the command
	execResize = 'r' // the terminal's columns and rows, two bytes each
	execOutput = 'o' // from the command
	execExit   = 'x' // how the command ended, four bytes
	execError  = 'e' // why the stream ended early

	// maxExecFrame bounds a frame either side sends.
	maxExecFrame = 1 << 20
	// execUpgrade is the protocol the agent's exec stream switches to.
	execUpgrade = "racksail-exec"
)

// ExecContainerInput starts a command in a container.
type ExecContainerInput struct {
	Engine system.EngineRef `json:"engine" doc:"The engine the container runs in"`
	// Name is the container's.
	Name    string   `json:"name" doc:"The container"`
	Command []string `json:"command" doc:"The command and its arguments"`
	User    string   `json:"user,omitempty" doc:"Who it runs as in the container; the container's user when empty"`
	Tty     bool     `json:"tty,omitempty" doc:"Whether it gets a terminal"`
	Cols    uint16   `json:"cols,omitempty" maximum:"65535" doc:"The terminal's width, in columns"`
	Rows    uint16   `json:"rows,omitempty" maximum:"65535" doc:"The terminal's height, in rows"`
}

var execUserPattern = lazyregexp.New(`^[a-zA-Z0-9_.-]{1,64}(:[a-zA-Z0-9_.-]{1,64})?$`)

// Validate implements Input.
func (in ExecContainerInput) Validate() error {
	if err := in.Engine.ValidateNamed(); err != nil {
		return err
	}
	if !system.ValidContainerName(in.Name) {
		return fmt.Errorf("container name %q", in.Name)
	}
	if len(in.Command) == 0 || len(in.Command) > 64 {
		return fmt.Errorf("a command needs between 1 and 64 words")
	}
	for _, a := range in.Command {
		if len(a) > 4096 || bytes.IndexByte([]byte(a), 0) >= 0 {
			return fmt.Errorf("a word of the command is too long or holds a NUL byte")
		}
	}
	if in.User != "" && !execUserPattern.MatchString(in.User) {
		return fmt.Errorf("user %q", in.User)
	}
	if in.Cols > 1000 || in.Rows > 1000 {
		return fmt.Errorf("a terminal of %dx%d", in.Cols, in.Rows)
	}
	return nil
}

// ExecStream is a command running in a container.
type ExecStream interface {
	// Read returns what the command writes, and io.EOF once it ended.
	io.Reader
	// Send passes input to the command.
	Send(p []byte) error
	// Resize changes the size of its terminal.
	Resize(cols, rows uint16) error
	// Wait returns how the command ended, once its output was read to the
	// end.
	Wait() (int, error)
	// Close ends the stream, and the command with it.
	Close() error
}

// ContainerExec runs commands in containers. The clients of the local
// agent and of agents on other servers implement it.
type ContainerExec interface {
	ExecContainer(ctx context.Context, in ExecContainerInput) (ExecStream, error)
}

// CheckTakesServer refuses a container of the server's own engine that
// gets what, something with which it could take the server over, as
// system.ContainerSpec.TakesServer names it, unless root made
// system.PrivilegedContainersMarker.
func CheckTakesServer(ctx context.Context, env *Env, name, what string) error {
	if what == "" {
		return nil
	}
	if _, err := env.System.Files.Stat(ctx, system.PrivilegedContainersMarker); err == nil {
		return nil
	}
	return ErrTakesServer.New("name", name, "what", what, "marker", system.PrivilegedContainersMarker)
}

// startExec validates, starts and audits a command in a container.
func startExec(ctx context.Context, env *Env, in ExecContainerInput) (system.ExecSession, error) {
	var session system.ExecSession
	err := runStream(ctx, env, "ExecContainer", in, func() (bool, error) {
		e, err := engineFor(ctx, env, in.Engine)
		if err != nil {
			return false, err
		}
		// A command in a container of the server's engine has whatever the
		// container was given, so one that could take the server over
		// needs root's leave as making it does.
		if !e.Rootless() {
			info, err := env.System.Containers.InspectContainer(ctx, e, in.Name)
			if err != nil {
				return false, err
			}
			if err := CheckTakesServer(ctx, env, in.Name, info.TakesServer()); err != nil {
				return false, err
			}
		}
		s, err := env.System.Containers.Exec(ctx, e, in.Name, system.ExecSpec{Cmd: in.Command, User: in.User, Tty: in.Tty, Cols: in.Cols, Rows: in.Rows})
		if err != nil {
			return false, err
		}
		session = s
		return true, nil
	})
	return session, err
}

// localExec is a command started in the agent's own process.
type localExec struct {
	s    system.ExecSession
	ctx  context.Context
	once sync.Once
}

func (l *localExec) Read(p []byte) (int, error) { return l.s.Read(p) }

func (l *localExec) Send(p []byte) error {
	_, err := l.s.Write(p)
	return err
}

func (l *localExec) Resize(cols, rows uint16) error { return l.s.Resize(l.ctx, cols, rows) }

func (l *localExec) Wait() (int, error) { return l.s.ExitCode(l.ctx) }

func (l *localExec) Close() error {
	var err error
	l.once.Do(func() { err = l.s.Close() })
	return err
}

// ExecContainer implements ContainerExec.
func (l *Local) ExecContainer(ctx context.Context, in ExecContainerInput) (ExecStream, error) {
	s, err := startExec(ctx, l.env(), in)
	if err != nil {
		return nil, err
	}
	return &localExec{s: s, ctx: ctx}, nil
}

// writeFrame sends one frame.
func writeFrame(w io.Writer, kind byte, payload []byte) error {
	header := make([]byte, 5, 5+len(payload))
	header[0] = kind
	binary.BigEndian.PutUint32(header[1:], uint32(len(payload)))
	_, err := w.Write(append(header, payload...))
	return err
}

// readFrame reads one frame.
func readFrame(r io.Reader) (byte, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, err
	}
	size := binary.BigEndian.Uint32(header[1:])
	if size > maxExecFrame {
		return 0, nil, fmt.Errorf("a frame of %d bytes is too large", size)
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return header[0], payload, nil
}

// serveExec runs a command for a caller over the connection it handed
// over: frames from the caller go to the command, and what the command
// writes goes back until it ends.
func (s *Server) serveExec(w http.ResponseWriter, r *http.Request) {
	var in ExecContainerInput
	if !decodeStreamInput(w, r, "ExecContainer", &in) {
		return
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	session, err := startExec(ctx, s.env(r.Context(), false, ""), in)
	if err != nil {
		writeProblem(w, err)
		return
	}
	defer session.Close()
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		s.log.Warn("taking over the exec connection", "error", err)
		writeProblem(w, err)
		return
	}
	defer conn.Close()
	if _, err := rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + execUpgrade + "\r\n\r\n"); err != nil {
		return
	}
	if err := rw.Flush(); err != nil {
		return
	}
	var mu sync.Mutex
	send := func(kind byte, payload []byte) error {
		mu.Lock()
		defer mu.Unlock()
		if err := writeFrame(rw, kind, payload); err != nil {
			return err
		}
		return rw.Flush()
	}
	go func() {
		defer cancel()
		for {
			kind, payload, err := readFrame(rw)
			if err != nil {
				session.Close()
				return
			}
			switch kind {
			case execInput:
				if _, err := session.Write(payload); err != nil {
					return
				}
			case execResize:
				if len(payload) == 4 {
					_ = session.Resize(ctx, binary.BigEndian.Uint16(payload), binary.BigEndian.Uint16(payload[2:]))
				}
			}
		}
	}()
	buf := make([]byte, 32<<10)
	for {
		n, err := session.Read(buf)
		if n > 0 {
			if send(execOutput, buf[:n]) != nil {
				return
			}
		}
		if err != nil {
			break
		}
	}
	wait, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	code, err := session.ExitCode(wait)
	if err != nil {
		_ = send(execError, []byte(err.Error()))
		return
	}
	var payload [4]byte
	binary.BigEndian.PutUint32(payload[:], uint32(int32(code)))
	_ = send(execExit, payload[:])
}

// registerExecStream adds the exec stream, documented with the other
// streams.
func (s *Server) registerExecStream() {
	doc := s.api.OpenAPI()
	schema := doc.Components.Schemas.Schema(reflect.TypeFor[ExecContainerInput](), true, "")
	problem := map[string]*huma.MediaType{"application/problem+json": {Schema: doc.Components.Schemas.Schema(reflect.TypeFor[problemDoc](), true, "")}}
	doc.AddOperation(&huma.Operation{
		OperationID: "streamExecContainer", Method: http.MethodPost, Path: "/v1/streams/ExecContainer",
		Summary: "Run a command in a container",
		Description: "Starts a command in a running container and, with Upgrade: " + execUpgrade + ", takes the connection over: " +
			"both sides then send frames of a type byte, a four-byte length and the payload. The caller sends input (i) and terminal sizes (r); " +
			"the agent sends output (o) and, once the command ends, its exit code (x) or why it couldn't tell (e).",
		Tags:        []string{"streams"},
		RequestBody: &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}},
		Responses: map[string]*huma.Response{
			"101":     {Description: "The command runs; the connection carries its frames"},
			"default": {Description: "Error", Content: problem},
		},
	})
	s.mux.HandleFunc("POST /v1/streams/ExecContainer", s.serveExec)
}

// remoteExec is a command running through an agent reached over HTTP.
type remoteExec struct {
	conn io.ReadWriteCloser
	r    *bufio.Reader
	mu   sync.Mutex
	left []byte
	code *int
	err  error
}

func (e *remoteExec) Read(p []byte) (int, error) {
	for len(e.left) == 0 {
		if e.code != nil || e.err != nil {
			return 0, io.EOF
		}
		kind, payload, err := readFrame(e.r)
		if err != nil {
			e.err = err
			return 0, io.EOF
		}
		switch kind {
		case execOutput:
			e.left = payload
		case execExit:
			if len(payload) == 4 {
				code := int(int32(binary.BigEndian.Uint32(payload)))
				e.code = &code
			}
		case execError:
			e.err = errors.New(string(payload))
		}
	}
	n := copy(p, e.left)
	e.left = e.left[n:]
	return n, nil
}

func (e *remoteExec) Send(p []byte) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return writeFrame(e.conn, execInput, p)
}

func (e *remoteExec) Resize(cols, rows uint16) error {
	var payload [4]byte
	binary.BigEndian.PutUint16(payload[:], cols)
	binary.BigEndian.PutUint16(payload[2:], rows)
	e.mu.Lock()
	defer e.mu.Unlock()
	return writeFrame(e.conn, execResize, payload[:])
}

func (e *remoteExec) Wait() (int, error) {
	if e.code != nil {
		return *e.code, nil
	}
	if e.err != nil && !errors.Is(e.err, io.EOF) {
		return -1, e.err
	}
	return -1, errors.New("the command's stream ended before it said how the command ended")
}

func (e *remoteExec) Close() error { return e.conn.Close() }

// ExecContainer implements ContainerExec.
func (c *HTTPClient) ExecContainer(ctx context.Context, in ExecContainerInput) (ExecStream, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/streams/ExecContainer", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", execUpgrade)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, ErrUnreachable.Wrap(err, "reason", err.Error())
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, problemError(req.URL.Path, resp.Status, data)
	}
	conn, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		resp.Body.Close()
		return nil, ErrUnreachable.New("reason", "the agent's connection can't carry the command")
	}
	return &remoteExec{conn: conn, r: bufio.NewReader(conn)}, nil
}
