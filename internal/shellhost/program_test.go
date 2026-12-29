package shellhost

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// programHostAt serves a program's sessions on sockets in a temporary
// directory, as systemd would start its host.
type programHostAt struct {
	sock, tools, home string
	// ended has something in it once a host ended.
	ended chan struct{}
}

func startProgram(t *testing.T, p Program) *programHostAt {
	t.Helper()
	dir := shortDir(t)
	h := &programHostAt{
		sock: filepath.Join(dir, "host.sock"), tools: filepath.Join(dir, "tools.sock"), home: filepath.Join(dir, "home"),
		ended: make(chan struct{}, 1),
	}
	ln, err := net.Listen("unix", h.sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		// systemd keeps the socket, passes each host a copy of it, and
		// starts another for what connects once one ended.
		for ctx.Err() == nil {
			passed, err := passedCopy(ln)
			if err == nil {
				err = ServeProgram(ctx, passed, ProgramOptions{
					Program: p, User: "racksail-term-0123456789ab", Home: h.home, ToolsSocket: h.tools, Racksail: "/usr/bin/racksail",
				})
			}
			if err != nil {
				done <- err
				return
			}
			select {
			case h.ended <- struct{}{}:
			default:
			}
		}
		done <- nil
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("the host ended with %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("the host didn't stop")
		}
		ln.Close()
	})
	return h
}

// passedCopy is the socket a listener holds as a host gets it.
func passedCopy(ln net.Listener) (net.Listener, error) {
	f, err := ln.(*net.UnixListener).File()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return net.FileListener(f)
}

func (h *programHostAt) dial(t *testing.T, hello system.ShellHello) *system.ShellClient {
	t.Helper()
	conn, err := net.Dial("unix", h.sock)
	if err != nil {
		t.Fatal(err)
	}
	client, err := system.DialShell(conn, hello)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}

// joinedProgram is a program's side of the panel's tools.
type joinedProgram struct {
	in   *io.PipeWriter
	out  *bufio.Reader
	done chan error
}

func (h *programHostAt) joinTools(t *testing.T, session string) *joinedProgram {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	j := &joinedProgram{in: inW, out: bufio.NewReader(outR), done: make(chan error, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); inW.Close(); outR.Close() })
	// The host listens for programs as soon as it serves its own socket.
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, err := net.Dial("unix", h.tools)
		if err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	go func() {
		err := joinTools(ctx, h.tools, session, inR, outW)
		outW.Close()
		j.done <- err
	}()
	return j
}

func (j *joinedProgram) say(t *testing.T, msg string) {
	t.Helper()
	if _, err := io.WriteString(j.in, msg+"\n"); err != nil {
		t.Fatal(err)
	}
}

func (j *joinedProgram) hear(t *testing.T) string {
	t.Helper()
	line, err := j.out.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(line, "\n")
}

// asked reads what the program's connections ask the panel.
func asked(t *testing.T, r *bufio.Reader) system.ProgramMessage {
	t.Helper()
	line, err := ReadLine(r, system.MaxProgramMessage)
	if err != nil {
		t.Fatal(err)
	}
	var m system.ProgramMessage
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatalf("%v in %.200q", err, line)
	}
	return m
}

func answer(t *testing.T, w io.Writer, client uint64, msg string) {
	t.Helper()
	data, err := FormatMessage(system.ProgramMessage{Client: client, Message: json.RawMessage(msg)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
}

// What a program asks of the panel's tools goes to the session the panel
// opened for its terminal, and each answer back to the connection that
// asked, whatever its size and in whatever order they come.
func TestProgramsReachThePanelsTools(t *testing.T) {
	h := startProgram(t, Program{Name: "test"})
	panel := h.dial(t, system.ShellHello{Command: "tools terminal-one"})
	r := bufio.NewReader(panel)
	first, second := h.joinTools(t, "terminal-one"), h.joinTools(t, "terminal-one")
	first.say(t, `{"id":1,"method":"first"}`)
	one := asked(t, r)
	second.say(t, `{"id":1,"method":"second"}`)
	two := asked(t, r)
	if string(one.Message) != `{"id":1,"method":"first"}` || string(two.Message) != `{"id":1,"method":"second"}` || one.Client == two.Client {
		t.Fatalf("asked %+v and %+v", one, two)
	}
	answer(t, panel, two.Client, `{"id":1,"result":"for the second"}`)
	big := `{"id":1,"result":"` + strings.Repeat("a", 300<<10) + `"}`
	answer(t, panel, one.Client, big)
	if got := second.hear(t); got != `{"id":1,"result":"for the second"}` {
		t.Errorf("the second heard %q", got)
	}
	if got := first.hear(t); got != big {
		t.Errorf("the first heard %d bytes, want %d", len(got), len(big))
	}
	long := `{"id":2,"method":"` + strings.Repeat("b", 200<<10) + `"}`
	go func() { _, _ = io.WriteString(first.in, long+"\n") }()
	if got := asked(t, r); string(got.Message) != long || got.Client != one.Client {
		t.Errorf("asked %d bytes from %d, want %d from %d", len(got.Message), got.Client, len(long), one.Client)
	}
	// An answer to one that is gone, or that can't be read, is dropped.
	answer(t, panel, 9999, `{}`)
	if _, err := panel.Write([]byte("not a message\n")); err != nil {
		t.Fatal(err)
	}
	answer(t, panel, one.Client, `{"id":2}`)
	if got := first.hear(t); got != `{"id":2}` {
		t.Errorf("the first then heard %q", got)
	}
	// One that says something else than JSON is let go; the other stays.
	second.say(t, "not JSON")
	if err := <-second.done; err != nil {
		t.Errorf("the second ended with %v", err)
	}
	// The tools end with the panel's session.
	panel.Close()
	select {
	case err := <-first.done:
		if err != nil {
			t.Errorf("the first ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the program kept the tools after the panel closed them")
	}
}

// A program that asks before the panel opened its tools waits for them,
// and gets those of its own terminal alone.
func TestProgramsWaitForTheirTools(t *testing.T) {
	h := startProgram(t, Program{Name: "test"})
	other := h.dial(t, system.ShellHello{Command: "tools terminal-other"})
	early := h.joinTools(t, "terminal-mine")
	go func() { _, _ = io.WriteString(early.in, `{"id":1}`+"\n") }()
	time.Sleep(50 * time.Millisecond)
	mine := h.dial(t, system.ShellHello{Command: "tools terminal-mine"})
	if got := asked(t, bufio.NewReader(mine)); string(got.Message) != `{"id":1}` {
		t.Errorf("asked %s", got.Message)
	}
	heard := make(chan struct{})
	go func() {
		defer close(heard)
		_, _ = io.Copy(io.Discard, other)
	}()
	select {
	case <-heard:
		t.Error("the other terminal's tools closed")
	case <-time.After(50 * time.Millisecond):
	}
	// A terminal's tools open once.
	again := h.dial(t, system.ShellHello{Command: "tools terminal-mine"})
	if _, err := io.Copy(io.Discard, again); err != nil {
		t.Fatal(err)
	}
	if code, ended := again.ExitCode(); !ended || code != 1 {
		t.Errorf("a second session with the same tools ended %v with %d", ended, code)
	}
}

// A program host ends as its last session does, not before, so that
// nothing a program left running stays behind, and what connects just then
// is served all the same.
func TestProgramHostsEndWithTheirLastSession(t *testing.T) {
	h := startProgram(t, Program{Name: "test"})
	one, two := h.dial(t, system.ShellHello{Command: "tools terminal-one"}), h.dial(t, system.ShellHello{Command: "tools terminal-two"})
	for name, session := range map[string]*system.ShellClient{"terminal-one": one, "terminal-two": two} {
		h.joinTools(t, name).say(t, `{"id":1}`)
		asked(t, bufio.NewReader(session))
	}
	one.Close()
	select {
	case <-h.ended:
		t.Fatal("the host ended with a session open")
	case <-time.After(100 * time.Millisecond):
	}
	two.Close()
	select {
	case <-h.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the host stays without a session")
	}

	// Each of these ends the host, unless another came meanwhile.
	refused := func() error {
		conn, err := net.Dial("unix", h.sock)
		if err != nil {
			return err
		}
		c, err := system.DialShell(conn, system.ShellHello{Command: "nothing"})
		if err != nil {
			return errors.Join(err, conn.Close())
		}
		defer c.Close()
		if _, err := io.Copy(io.Discard, c); err != nil {
			return err
		}
		if _, ended := c.ExitCode(); !ended {
			return errors.New("a connection was dropped without a word")
		}
		return nil
	}
	errs := make(chan error)
	const clients, each = 8, 25
	for range clients {
		go func() {
			for range each {
				if err := refused(); err != nil {
					errs <- err
					return
				}
			}
			errs <- nil
		}()
	}
	for range clients {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

// A host waits neither for a connection that doesn't say what it is for
// nor for a first one that never comes.
func TestHostsDontWaitForSilence(t *testing.T) {
	for name, connects := range map[string]bool{"a connection that says nothing": true, "no connection": false} {
		dir := shortDir(t)
		sock := filepath.Join(dir, "host.sock")
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		o := ProgramOptions{Program: Program{Name: "test"}, Home: dir, ToolsSocket: filepath.Join(dir, "tools.sock")}
		if connects {
			o.hello = 50 * time.Millisecond
			conn, err := net.Dial("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
		} else {
			o.first = 50 * time.Millisecond
		}
		done := make(chan error, 1)
		go func() { done <- ServeProgram(t.Context(), ln, o) }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%s: the host ended with %v", name, err)
			}
		case <-time.After(10 * time.Second):
			t.Errorf("%s keeps the host going", name)
		}
	}
}

// Sessions a program host doesn't take say why and end.
func TestProgramHostRefuses(t *testing.T) {
	h := startProgram(t, Program{Name: "test", Path: "/bin/false", Args: func(ProgramSession) []string { return nil }})
	for _, tc := range []struct {
		hello system.ShellHello
		want  string
	}{
		{system.ShellHello{Command: "rm -rf /"}, "a program's session"},
		{system.ShellHello{Command: "new short"}, "a program's terminal"},
		{system.ShellHello{Command: "new terminal-one; id"}, "a program's terminal"},
		{system.ShellHello{Command: "new terminal-one"}, "runs on a terminal"},
	} {
		c := h.dial(t, tc.hello)
		var out bytes.Buffer
		if _, err := out.ReadFrom(c); err != nil {
			t.Fatal(err)
		}
		if code, ended := c.ExitCode(); !ended || code != 1 || !strings.Contains(out.String(), tc.want) {
			t.Errorf("%q: ended %v with %d: %q", tc.hello.Command, ended, code, out.String())
		}
	}
	for _, bad := range []string{"", "short", "terminal one", "terminal-one\n"} {
		if err := joinTools(context.Background(), h.tools, bad, strings.NewReader(""), io.Discard); err == nil {
			t.Errorf("joined the tools of %s", strconv.Quote(bad))
		}
	}
}

// A program named without a directory is the first one of that name that
// can be run, wherever its package put it, and one that isn't there says so.
func TestProgramsAreFoundByName(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	defer func(dirs []string) { programPath = dirs }(programPath)
	programPath = []string{filepath.Join(first, "missing"), first, second}
	for file, mode := range map[string]os.FileMode{
		filepath.Join(first, "assistant"): 0o644, filepath.Join(second, "assistant"): 0o755, filepath.Join(second, "other"): 0o644,
	} {
		if err := os.WriteFile(file, []byte("#!/bin/sh\n"), mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(first, "other"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := (Program{Path: "assistant"}).executable(); err != nil || got != filepath.Join(second, "assistant") {
		t.Errorf("found %q, %v", got, err)
	}
	for _, name := range []string{"other", "nothing"} {
		if got, err := (Program{Path: name}).executable(); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("%s is %q, %v", name, got, err)
		}
	}
	if got, err := (Program{Path: "/opt/vendor/assistant"}).executable(); err != nil || got != "/opt/vendor/assistant" {
		t.Errorf("a program's own place = %q, %v", got, err)
	}

	h := startProgram(t, Program{Name: "test", Path: "nothing", Args: func(ProgramSession) []string { return nil }})
	c := h.dial(t, system.ShellHello{Command: "new terminal-one", PTY: true, Term: "xterm", Cols: 80, Rows: 24})
	var out bytes.Buffer
	if _, err := out.ReadFrom(c); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "nothing isn't installed on this server") {
		t.Errorf("a program that isn't there showed %q", out.String())
	}
}

// Lines end where they should, and one that never does isn't kept.
func TestReadLine(t *testing.T) {
	r := bufio.NewReaderSize(strings.NewReader("one\r\n\n"+strings.Repeat("x", 100)+"\nunfinished"), 16)
	for _, want := range []string{"one", "", strings.Repeat("x", 100)} {
		got, err := ReadLine(r, 200)
		if err != nil || string(got) != want {
			t.Errorf("read %q, %v; want %q", got, err, want)
		}
	}
	if _, err := ReadLine(r, 200); err != io.ErrUnexpectedEOF {
		t.Errorf("an unfinished line = %v", err)
	}
	if _, err := ReadLine(r, 200); err != io.EOF {
		t.Errorf("the end = %v", err)
	}
	if _, err := ReadLine(bufio.NewReaderSize(strings.NewReader(strings.Repeat("y", 100)), 16), 50); err == nil {
		t.Error("read a line longer than the limit")
	}
}
