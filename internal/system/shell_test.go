package system

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// A hello is one line of JSON the host checks before it acts on it.
func TestShellHello(t *testing.T) {
	var buf bytes.Buffer
	in := ShellHello{Version: ShellProtocol, PTY: true, Term: "xterm-256color", Cols: 120, Rows: 40, Dir: "sites/a", Lang: "en_US.UTF-8"}
	if err := WriteShellHello(&buf, in); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(buf.String(), "}\n") || strings.Count(buf.String(), "\n") != 1 {
		t.Fatalf("hello = %q", buf.String())
	}
	got, err := ReadShellHello(bufio.NewReader(&buf))
	if err != nil || got != in {
		t.Fatalf("read back = %+v, %v", got, err)
	}
	if got.StartDir() != "sites/a" || (ShellHello{}).StartDir() != "." {
		t.Errorf("start dirs = %q, %q", got.StartDir(), (ShellHello{}).StartDir())
	}

	for name, line := range map[string]string{
		"another version":     `{"version":2}`,
		"an unknown field":    `{"version":1,"user":"root"}`,
		"a terminal too wide": `{"version":1,"cols":1001}`,
		"a terminal type":     `{"version":1,"term":"xterm; rm -rf /"}`,
		"a folder above":      `{"version":1,"dir":"../other"}`,
		"an absolute folder":  `{"version":1,"dir":"/etc"}`,
		"a locale":            `{"version":1,"lang":"en_US.UTF-8\n"}`,
		"a NUL in a command":  `{"version":1,"command":"ls\u0000-la"}`,
		"not JSON":            `hello`,
		"too long":            `{"version":1,"command":"` + strings.Repeat("x", maxShellHello) + `"}`,
	} {
		if _, err := ReadShellHello(bufio.NewReader(strings.NewReader(line + "\n"))); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	// A hello cut off before its line ends isn't one.
	if _, err := ReadShellHello(bufio.NewReader(strings.NewReader(`{"version":1`))); err == nil {
		t.Error("a hello without its line's end was taken")
	}
}

// Frames carry a type, a length and what they hold, and no more than a
// frame holds.
func TestShellFrames(t *testing.T) {
	var buf bytes.Buffer
	for _, f := range []struct {
		typ  byte
		data []byte
	}{{ShellFrameInput, []byte("ls\n")}, {ShellFrameResize, ShellSize(132, 43)}, {ShellFrameEOF, nil}, {ShellFrameExit, ShellExitCode(-1)}} {
		if err := WriteShellFrame(&buf, f.typ, f.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := WriteShellFrame(&buf, ShellFrameOutput, make([]byte, MaxShellFrame+1)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("writing a frame too large = %v", err)
	}
	b := make([]byte, MaxShellFrame)
	typ, data, err := ReadShellFrame(&buf, b)
	if err != nil || typ != ShellFrameInput || string(data) != "ls\n" {
		t.Fatalf("first = %q %q, %v", typ, data, err)
	}
	typ, data, err = ReadShellFrame(&buf, b)
	cols, rows, ok := ParseShellSize(data)
	if err != nil || typ != ShellFrameResize || !ok || cols != 132 || rows != 43 {
		t.Fatalf("resize = %q %d %d %v, %v", typ, cols, rows, ok, err)
	}
	if typ, data, err = ReadShellFrame(&buf, b); err != nil || typ != ShellFrameEOF || len(data) != 0 {
		t.Fatalf("end of input = %q %q, %v", typ, data, err)
	}
	if typ, data, err = ReadShellFrame(&buf, b); err != nil || typ != ShellFrameExit || !bytes.Equal(data, []byte{0xff, 0xff, 0xff, 0xff}) {
		t.Fatalf("exit = %q %x, %v", typ, data, err)
	}
	if _, _, err := ReadShellFrame(&buf, b); !errors.Is(err, io.EOF) {
		t.Errorf("after the last frame = %v", err)
	}
	// A length beyond what a frame holds is refused before it is read.
	if _, _, err := ReadShellFrame(bytes.NewReader([]byte{ShellFrameOutput, 0, 1, 0, 1}), b); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a frame claiming too much = %v", err)
	}
	if _, _, err := ReadShellFrame(bytes.NewReader([]byte{ShellFrameOutput, 0, 0, 0, 5, 'a'}), b); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a frame cut short = %v", err)
	}
	if _, _, ok := ParseShellSize([]byte{1, 2, 3}); ok {
		t.Error("a size of three bytes was read")
	}
	if cols, rows, _ := ParseShellSize(ShellSize(-5, 70000)); cols != 0 || rows != 65535 {
		t.Errorf("sizes out of range = %d, %d", cols, rows)
	}
}

// fakeHost is the host's end of a session, played by a test.
type fakeHost struct {
	t     *testing.T
	conn  net.Conn
	r     *bufio.Reader
	hello ShellHello
}

func dialFake(t *testing.T, h ShellHello) (*ShellClient, *fakeHost) {
	t.Helper()
	client, host := net.Pipe()
	t.Cleanup(func() { client.Close(); host.Close() })
	_ = host.SetDeadline(time.Now().Add(10 * time.Second))
	f := &fakeHost{t: t, conn: host, r: bufio.NewReader(host)}
	done := make(chan error, 1)
	go func() {
		var err error
		f.hello, err = ReadShellHello(f.r)
		done <- err
	}()
	c, err := DialShell(client, h)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return c, f
}

func (f *fakeHost) send(typ byte, data []byte) {
	if err := WriteShellFrame(f.conn, typ, data); err != nil {
		f.t.Error(err)
	}
}

func (f *fakeHost) next() (byte, []byte) {
	typ, data, err := ReadShellFrame(f.r, make([]byte, MaxShellFrame))
	if err != nil {
		f.t.Fatal(err)
	}
	return typ, data
}

// The client sends what is typed in frames, and reads what the shell
// writes until it says how it exited.
func TestShellClient(t *testing.T) {
	c, host := dialFake(t, ShellHello{PTY: true, Cols: 80, Rows: 24, Term: "xterm"})
	if host.hello.Version != ShellProtocol || !host.hello.PTY || host.hello.Cols != 80 {
		t.Fatalf("the host was told %+v", host.hello)
	}

	big := bytes.Repeat([]byte("y"), MaxShellFrame+10)
	go func() {
		if _, err := c.Write(big); err != nil {
			t.Error(err)
		}
		if err := c.Resize(100, 30); err != nil {
			t.Error(err)
		}
		if err := c.CloseInput(); err != nil {
			t.Error(err)
		}
	}()
	// What is typed comes in frames no larger than a frame holds.
	typ, first := host.next()
	_, second := host.next()
	if typ != ShellFrameInput || len(first) != MaxShellFrame || len(second) != 10 {
		t.Errorf("input frames = %q %d %d", typ, len(first), len(second))
	}
	if typ, data := host.next(); typ != ShellFrameResize || !bytes.Equal(data, ShellSize(100, 30)) {
		t.Errorf("resize = %q %v", typ, data)
	}
	if typ, _ := host.next(); typ != ShellFrameEOF {
		t.Errorf("end of input = %q", typ)
	}

	go func() {
		host.send(ShellFrameOutput, []byte("hello "))
		host.send(ShellFrameError, []byte("warning\n"))
		host.send(ShellFrameOutput, []byte("world\n"))
		host.send(ShellFrameExit, ShellExitCode(3))
	}()
	got, err := io.ReadAll(c)
	if err != nil || string(got) != "hello warning\nworld\n" {
		t.Errorf("read = %q, %v", got, err)
	}
	if code, exited := c.ExitCode(); !exited || code != 3 {
		t.Errorf("exit = %d, %v", code, exited)
	}
}

// A command run with pipes keeps its standard error apart when the client
// asks, and a host that goes without saying how the shell exited leaves
// it unknown.
func TestShellClientStderr(t *testing.T) {
	c, host := dialFake(t, ShellHello{Command: "make"})
	var stderr bytes.Buffer
	c.Stderr = &stderr
	go func() {
		host.send(ShellFrameOutput, []byte("built\n"))
		host.send(ShellFrameError, []byte("1 warning\n"))
		host.conn.Close()
	}()
	got, err := io.ReadAll(c)
	if err != nil || string(got) != "built\n" || stderr.String() != "1 warning\n" {
		t.Errorf("out %q, err %q, %v", got, stderr.String(), err)
	}
	if _, exited := c.ExitCode(); exited {
		t.Error("the shell exited, by the client")
	}

	// A frame of a type the protocol doesn't have ends the session.
	c, host = dialFake(t, ShellHello{})
	go host.send('z', []byte("?"))
	if _, err := c.Read(make([]byte, 10)); !errors.Is(err, ErrInvalid) {
		t.Errorf("an unknown frame = %v", err)
	}
	if err := c.Close(); err != nil {
		t.Error(err)
	}
	// A hello the host would refuse is never sent.
	client, _ := net.Pipe()
	defer client.Close()
	if _, err := DialShell(client, ShellHello{Cols: 5000}); !errors.Is(err, ErrInvalid) {
		t.Errorf("dialing with a bad hello = %v", err)
	}
}
