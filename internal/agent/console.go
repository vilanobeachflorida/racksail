package agent

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A console stream connects the panel to an instance's console for as
// long as someone has it open: its serial console as text, or its screen
// as the SPICE protocol. Over HTTP it is an upgraded connection, on which
// the agent sends what the console shows as it comes, and the panel sends
// frames: what is typed, and the terminal's size when it changes.

// consoleProtocol is what a console stream's Upgrade header names.
const consoleProtocol = "racksail-console"

// Frames the panel sends on a console stream: a byte saying what the frame
// is, its length as four bytes, big-endian, and the frame.
const (
	frameInput  = 'i'
	frameResize = 'r'
	// maxFrame bounds what one frame carries.
	maxFrame = 64 << 10
)

// Consoles connect to instances' consoles. The agent's local client and
// its HTTP client implement it.
type Consoles interface {
	Console(ctx context.Context, in ConsoleInput) (system.Console, error)
}

// ConsoleInput names a console: the instance, the resource it belongs to,
// which must match, and which console.
type ConsoleInput struct {
	Instance string             `json:"instance" doc:"The instance"`
	Owner    string             `json:"owner" doc:"The resource the instance belongs to"`
	Kind     system.ConsoleKind `json:"kind" enum:"serial,vga" doc:"serial, or vga for the screen"`
}

// Validate implements Input.
func (in ConsoleInput) Validate() error {
	if err := (InstanceName{Name: in.Instance, Owner: in.Owner}).Validate(); err != nil {
		return err
	}
	if in.Kind != system.ConsoleSerial && in.Kind != system.ConsoleVGA {
		return fmt.Errorf("console %q", in.Kind)
	}
	return nil
}

// openConsole checks, opens and audits a console.
func openConsole(ctx context.Context, env *Env, in ConsoleInput) (system.Console, error) {
	start := time.Now()
	const op = "streams/Console"
	markAudited(ctx)
	if err := in.Validate(); err != nil {
		err = ErrInvalidInput.Wrap(err, "op", op, "reason", err.Error())
		env.audit(op, in, nil, nil, err, start)
		return nil, err
	}
	con, err := func() (system.Console, error) {
		if _, err := owned(ctx, env, op, InstanceName{Name: in.Instance, Owner: in.Owner}); err != nil {
			return nil, err
		}
		return env.System.Virt.Console(ctx, in.Instance, in.Kind)
	}()
	if err != nil {
		err = failed(op, err)
	}
	env.audit(op, in, nil, Result{}, err, start)
	return con, err
}

// Console implements Consoles.
func (l *Local) Console(ctx context.Context, in ConsoleInput) (system.Console, error) {
	return openConsole(ctx, l.env(), in)
}

// registerConsole adds the console stream, documented with the others.
func (s *Server) registerConsole() {
	doc := s.api.OpenAPI()
	problem := map[string]*huma.MediaType{"application/problem+json": {Schema: doc.Components.Schemas.Schema(reflect.TypeFor[problemDoc](), true, "")}}
	doc.AddOperation(&huma.Operation{
		OperationID: "streamConsole", Method: http.MethodPost, Path: "/v1/streams/Console",
		Summary: "Connect to a machine's console",
		Description: "Upgrades the connection to the console of an instance Racksail manages, with Upgrade: " + consoleProtocol + ". " +
			"The agent then sends what the console shows; the panel sends frames of a type byte, i for what is typed or r for the terminal's size " +
			"as two big-endian 16-bit numbers, columns then rows, after the frame's length as a big-endian 32-bit number.",
		Tags: []string{"streams"},
		Parameters: []*huma.Param{
			{Name: "instance", In: "query", Required: true, Description: "The instance", Schema: &huma.Schema{Type: "string"}},
			{Name: "owner", In: "query", Required: true, Description: "The resource the instance belongs to", Schema: &huma.Schema{Type: "string"}},
			{Name: "kind", In: "query", Required: true, Description: "serial, or vga for the screen", Schema: &huma.Schema{Type: "string", Enum: []any{"serial", "vga"}}},
		},
		Responses: map[string]*huma.Response{
			"101":     {Description: "The console, on the upgraded connection"},
			"default": {Description: "Error", Content: problem},
		},
	})
	s.mux.HandleFunc("POST /v1/streams/Console", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		in := ConsoleInput{Instance: q.Get("instance"), Owner: q.Get("owner"), Kind: system.ConsoleKind(q.Get("kind"))}
		if !strings.EqualFold(r.Header.Get("Upgrade"), consoleProtocol) {
			markAudited(r.Context())
			err := ErrInvalidInput.New("op", "streams/Console", "reason", "the connection must be upgraded to "+consoleProtocol)
			s.env(r.Context(), false, store.ID(in.Owner)).audit("streams/Console", in, nil, nil, err, time.Now())
			writeProblem(w, err)
			return
		}
		con, err := openConsole(r.Context(), s.env(r.Context(), false, store.ID(in.Owner)), in)
		if err != nil {
			writeProblem(w, err)
			return
		}
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			con.Close()
			writeProblem(w, ErrFailed.Wrap(err, "op", "streams/Console", "reason", err.Error()))
			return
		}
		_ = conn.SetDeadline(time.Time{})
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + consoleProtocol + "\r\n\r\n")
		if err := buf.Flush(); err != nil {
			con.Close()
			conn.Close()
			return
		}
		serveConsole(buf.Reader, conn, con)
		conn.Close()
	})
}

// serveConsole copies what the console shows to w, and carries out the
// frames read from r, until either side ends.
func serveConsole(r io.Reader, w io.Writer, con system.Console) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(w, con)
		if c, ok := w.(io.Closer); ok {
			c.Close()
		}
	}()
	_ = readFrames(r, con)
	con.Close()
	<-done
}

// readFrames carries out the panel's frames until the stream ends.
func readFrames(r io.Reader, con system.Console) error {
	var hdr [5]byte
	buf := make([]byte, maxFrame)
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return err
		}
		n := binary.BigEndian.Uint32(hdr[1:])
		if n > maxFrame {
			return errors.New("a console frame is too large")
		}
		data := buf[:n]
		if _, err := io.ReadFull(r, data); err != nil {
			return err
		}
		switch hdr[0] {
		case frameInput:
			if _, err := con.Write(data); err != nil {
				return err
			}
		case frameResize:
			if n == 4 {
				_ = con.Resize(int(binary.BigEndian.Uint16(data[:2])), int(binary.BigEndian.Uint16(data[2:])))
			}
		default:
			return fmt.Errorf("unknown console frame %q", hdr[0])
		}
	}
}

// Console implements Consoles over the agent's HTTP API. ctx bounds the
// request; the console stays open until it is closed.
func (c *HTTPClient) Console(ctx context.Context, in ConsoleInput) (system.Console, error) {
	q := url.Values{"instance": {in.Instance}, "owner": {in.Owner}, "kind": {string(in.Kind)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/streams/Console?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", consoleProtocol)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, ErrUnreachable.Wrap(err, "reason", err.Error())
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, problemError(req.URL.Path, resp.Status, data)
	}
	rwc, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		resp.Body.Close()
		return nil, ErrFailed.New("op", "streams/Console", "reason", "the connection wasn't upgraded")
	}
	return &framedConsole{rwc: rwc}, nil
}

// framedConsole is the panel's end of a console stream: it reads what the
// console shows and writes frames.
type framedConsole struct {
	rwc io.ReadWriteCloser
	mu  sync.Mutex
}

func (f *framedConsole) Read(p []byte) (int, error) { return f.rwc.Read(p) }

func (f *framedConsole) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		chunk := p[:min(len(p), maxFrame)]
		if err := f.frame(frameInput, chunk); err != nil {
			return written, err
		}
		written += len(chunk)
		p = p[len(chunk):]
	}
	return written, nil
}

func (f *framedConsole) Resize(cols, rows int) error {
	var size [4]byte
	binary.BigEndian.PutUint16(size[:2], uint16(max(0, min(cols, 65535))))
	binary.BigEndian.PutUint16(size[2:], uint16(max(0, min(rows, 65535))))
	return f.frame(frameResize, size[:])
}

func (f *framedConsole) frame(kind byte, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	w := bufio.NewWriterSize(f.rwc, len(data)+5)
	w.WriteByte(kind)
	binary.Write(w, binary.BigEndian, uint32(len(data)))
	w.Write(data)
	return w.Flush()
}

func (f *framedConsole) Close() error { return f.rwc.Close() }
