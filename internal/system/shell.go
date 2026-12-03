package system

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// The shell protocol joins an account's shell host, which runs in the
// account's sandbox, to whoever connects to the account's shell socket: the
// agent, for the panel's web terminal, and the command an SSH sign-in of the
// account's shell login runs. The client starts with a hello, one line of
// JSON; then both sides send frames: a byte saying what the frame is, its
// length as a big-endian 32-bit number, and what it carries. The host's last
// frame says how the shell exited.

// ShellProtocol is the version of the protocol a hello asks for.
const ShellProtocol = 1

// Frames of the shell protocol.
const (
	// The client sends what is typed or piped in, the terminal's size as
	// two big-endian 16-bit numbers, columns then rows, and that no more
	// input follows, which only commands run with pipes read.
	ShellFrameInput  byte = 'i'
	ShellFrameResize byte = 'r'
	ShellFrameEOF    byte = 'c'
	// The host sends what the shell writes, what a command run with pipes
	// writes to its standard error, and how it exited, as a big-endian
	// 32-bit number, which is the last frame.
	ShellFrameOutput byte = 'o'
	ShellFrameError  byte = 'e'
	ShellFrameExit   byte = 'x'
)

// MaxShellFrame bounds what one frame carries.
const MaxShellFrame = 64 << 10

// maxShellHello bounds the hello's line.
const maxShellHello = 80 << 10

// ShellHello opens a session with a shell host.
type ShellHello struct {
	Version int `json:"version"`
	// PTY asks for a pseudo-terminal, as interactive shells have.
	// Without it, everything runs with pipes, as scp, rsync and SFTP need.
	PTY bool `json:"pty,omitempty"`
	// Command is run by the account's shell: what an SSH client asked
	// for, or empty for a login shell, which without a terminal reads its
	// commands from its input.
	Command string `json:"command,omitempty"`
	Term    string `json:"term,omitempty"`
	Cols    int    `json:"cols,omitempty"`
	Rows    int    `json:"rows,omitempty"`
	// Dir is where the shell starts, relative to the account's directory.
	Dir string `json:"dir,omitempty"`
	// Lang is the locale the client asked for, such as en_US.UTF-8.
	Lang string `json:"lang,omitempty"`
}

var langPattern = lazyregexp.New(`^[A-Za-z0-9_.@-]{1,64}$`)

// Validate checks a hello before the host acts on it.
func (h ShellHello) Validate() error {
	switch {
	case h.Version != ShellProtocol:
		return fmt.Errorf("shell protocol %d, not %d: %w", h.Version, ShellProtocol, ErrInvalid)
	case h.Cols < 0 || h.Cols > 1000 || h.Rows < 0 || h.Rows > 1000:
		return fmt.Errorf("a terminal of %d by %d: %w", h.Cols, h.Rows, ErrInvalid)
	case h.Term != "" && !termPattern.MatchString(h.Term):
		return fmt.Errorf("terminal type %q: %w", h.Term, ErrInvalid)
	case len(h.Command) > MaxShellFrame || strings.ContainsRune(h.Command, 0):
		return fmt.Errorf("a command longer than %d bytes or with a NUL in it: %w", MaxShellFrame, ErrInvalid)
	case h.Lang != "" && !langPattern.MatchString(h.Lang):
		return fmt.Errorf("locale %q: %w", h.Lang, ErrInvalid)
	}
	if h.Dir != "" {
		if _, err := CleanTreeName(h.Dir); err != nil {
			return err
		}
	}
	return nil
}

// StartDir returns the directory a shell starts in, relative to the
// account's directory: "." when the hello names none.
func (h ShellHello) StartDir() string {
	if h.Dir == "" {
		return "."
	}
	return path.Clean(h.Dir)
}

// WriteShellHello sends a hello as the protocol's first line.
func WriteShellHello(w io.Writer, h ShellHello) error {
	data, err := json.Marshal(h)
	if err != nil {
		return err
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

// ReadShellHello reads the first line of a session and checks it.
func ReadShellHello(r *bufio.Reader) (ShellHello, error) {
	var line []byte
	for {
		chunk, more, err := r.ReadLine()
		if err != nil {
			return ShellHello{}, err
		}
		line = append(line, chunk...)
		if len(line) > maxShellHello {
			return ShellHello{}, fmt.Errorf("a hello longer than %d bytes: %w", maxShellHello, ErrInvalid)
		}
		if !more {
			break
		}
	}
	var h ShellHello
	dec := json.NewDecoder(strings.NewReader(string(line)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&h); err != nil {
		return ShellHello{}, fmt.Errorf("reading the hello: %v: %w", err, ErrInvalid)
	}
	return h, h.Validate()
}

// WriteShellFrame sends one frame in a single write, so frames written from
// several goroutines under one lock never interleave.
func WriteShellFrame(w io.Writer, typ byte, data []byte) error {
	if len(data) > MaxShellFrame {
		return fmt.Errorf("a frame of %d bytes: %w", len(data), ErrTooLarge)
	}
	buf := make([]byte, 5+len(data))
	buf[0] = typ
	binary.BigEndian.PutUint32(buf[1:5], uint32(len(data)))
	copy(buf[5:], data)
	_, err := w.Write(buf)
	return err
}

// ReadShellFrame reads one frame into buf, which holds MaxShellFrame bytes,
// and returns its type and what it carries.
func ReadShellFrame(r io.Reader, buf []byte) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > MaxShellFrame || int(n) > len(buf) {
		return 0, nil, fmt.Errorf("a frame of %d bytes: %w", n, ErrTooLarge)
	}
	data := buf[:n]
	if _, err := io.ReadFull(r, data); err != nil {
		return 0, nil, err
	}
	return hdr[0], data, nil
}

// ShellSize encodes a terminal's size for a resize frame.
func ShellSize(cols, rows int) []byte {
	var b [4]byte
	binary.BigEndian.PutUint16(b[:2], uint16(max(0, min(cols, 65535))))
	binary.BigEndian.PutUint16(b[2:], uint16(max(0, min(rows, 65535))))
	return b[:]
}

// ParseShellSize decodes a resize frame.
func ParseShellSize(data []byte) (cols, rows int, ok bool) {
	if len(data) != 4 {
		return 0, 0, false
	}
	return int(binary.BigEndian.Uint16(data[:2])), int(binary.BigEndian.Uint16(data[2:])), true
}

// ShellExitCode encodes how a shell exited for its last frame.
func ShellExitCode(code int) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(int32(code)))
	return b[:]
}

// ShellClient is the client's end of a session with a shell host. Read
// returns what the shell writes, and io.EOF once it exited; Write sends
// what is typed. It is a Console, so the panel's terminal uses it as it
// does a machine's.
type ShellClient struct {
	conn io.ReadWriteCloser
	r    *bufio.Reader
	// Stderr, when set, takes what a command run with pipes writes to its
	// standard error; otherwise Read returns it with the rest.
	Stderr io.Writer

	wmu sync.Mutex
	rmu sync.Mutex
	buf []byte
	// pending is what is left of the frame Read is returning.
	pending []byte
	exited  bool
	code    int
}

// DialShell starts a session on a connection to a shell host.
func DialShell(conn io.ReadWriteCloser, h ShellHello) (*ShellClient, error) {
	h.Version = ShellProtocol
	if err := h.Validate(); err != nil {
		return nil, err
	}
	if err := WriteShellHello(conn, h); err != nil {
		return nil, err
	}
	return &ShellClient{conn: conn, r: bufio.NewReaderSize(conn, 64<<10), buf: make([]byte, MaxShellFrame)}, nil
}

// Read implements io.Reader.
func (c *ShellClient) Read(p []byte) (int, error) {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	for len(c.pending) == 0 {
		if c.exited {
			return 0, io.EOF
		}
		typ, data, err := ReadShellFrame(c.r, c.buf)
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				err = io.EOF
			}
			return 0, err
		}
		switch typ {
		case ShellFrameOutput:
			c.pending = data
		case ShellFrameError:
			if c.Stderr == nil {
				c.pending = data
			} else if _, err := c.Stderr.Write(data); err != nil {
				return 0, err
			}
		case ShellFrameExit:
			if len(data) == 4 {
				c.code = int(int32(binary.BigEndian.Uint32(data)))
			}
			c.exited = true
		default:
			return 0, fmt.Errorf("the shell host sent a frame of type %q: %w", typ, ErrInvalid)
		}
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

// Write implements io.Writer.
func (c *ShellClient) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		chunk := p[:min(len(p), MaxShellFrame)]
		if err := c.frame(ShellFrameInput, chunk); err != nil {
			return written, err
		}
		written += len(chunk)
		p = p[len(chunk):]
	}
	return written, nil
}

// Resize implements Console.
func (c *ShellClient) Resize(cols, rows int) error {
	return c.frame(ShellFrameResize, ShellSize(cols, rows))
}

// CloseInput says no more input follows, for a command run with pipes.
func (c *ShellClient) CloseInput() error { return c.frame(ShellFrameEOF, nil) }

// ExitCode returns how the shell exited, once Read has returned io.EOF.
func (c *ShellClient) ExitCode() (int, bool) {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	return c.code, c.exited
}

// Close ends the session; the host stops the shell when the connection
// goes.
func (c *ShellClient) Close() error { return c.conn.Close() }

func (c *ShellClient) frame(typ byte, data []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return WriteShellFrame(c.conn, typ, data)
}
