package shellhost

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/linux"
)

// Program is a program a host runs for someone. Only programs registered
// from init functions run, so what the panel asks for is never more than
// a name.
type Program struct {
	// Name is what the program is called in a host's command.
	Name string
	// Path is its executable: where it is, or the name it goes by on the
	// path every program gets, for one whose package may put it anywhere
	// there.
	Path string
	// Dir is the folder it starts in, within the person's directory.
	Dir string
	// Args are what it runs with.
	Args func(ProgramSession) []string
	// Env is set for it besides what every program gets.
	Env []string
	// Left reports whether it left something to go on with in the
	// person's directory; without anything, it starts afresh.
	Left func(home string) bool
}

// ProgramSession is what a program's arguments go by.
type ProgramSession struct {
	// Continue asks it to go on where it was left.
	Continue bool
	// Tools is the command that joins the program to the panel's tools,
	// which speaks to the program over its standard input and output.
	Tools []string
}

// programPath are the directories programs and what they run are found in.
var programPath = []string{"/usr/local/bin", "/usr/bin", "/bin"}

// executable is where the program is on the server.
func (p Program) executable() (string, error) {
	if filepath.IsAbs(p.Path) {
		return p.Path, nil
	}
	for _, dir := range programPath {
		file := filepath.Join(dir, p.Path)
		if fi, err := os.Stat(file); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return file, nil
		}
	}
	return "", fmt.Errorf("%s isn't installed on this server: %w", p.Path, system.ErrNotFound)
}

var programs = struct {
	sync.Mutex
	list []Program
}{}

// RegisterProgram adds a program hosts may run. Call it from an init
// function.
func RegisterProgram(p Program) {
	programs.Lock()
	defer programs.Unlock()
	programs.list = append(programs.list, p)
}

// programNamed finds a registered program.
func programNamed(name string) (Program, bool) {
	programs.Lock()
	defer programs.Unlock()
	i := slices.IndexFunc(programs.list, func(p Program) bool { return p.Name == name })
	if i < 0 {
		return Program{}, false
	}
	return programs.list[i], true
}

// ProgramOptions say how a program host runs.
type ProgramOptions struct {
	Program Program
	// User is the system user it runs as, and Home its directory.
	User string
	Home string
	// ToolsSocket is where the command that joins the program to the
	// panel's tools finds the host.
	ToolsSocket string
	// Racksail is the racksail executable, which that command is one of.
	Racksail string
	Log      *slog.Logger

	// first is how long the host waits for its first session, and hello
	// how long a connection may take to say what it is for; tests shorten
	// them.
	first, hello time.Duration
}

// DefaultToolsSocket is where the host and the programs in its sandbox
// meet: its temporary directory is its own.
const DefaultToolsSocket = "/tmp/racksail-tools.sock"

// firstWait is how long a program host waits for its first session: the
// connection systemd started it for is there already.
const firstWait = time.Minute

// ServeProgram serves sessions with a program on the listener systemd
// passed until the last one ends or ctx does. Nothing a program started
// stays behind then, however it detached itself: systemd ends all that is
// left in the host's service once the host is gone.
func ServeProgram(ctx context.Context, ln net.Listener, o ProgramOptions) error {
	if o.first <= 0 {
		o.first = firstWait
	}
	if o.hello <= 0 {
		o.hello = helloWait
	}
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if o.ToolsSocket == "" {
		o.ToolsSocket = DefaultToolsSocket
	}
	// A host that ended without its last word leaves its socket behind.
	if err := os.Remove(o.ToolsSocket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tools, err := net.Listen("unix", o.ToolsSocket)
	if err != nil {
		return fmt.Errorf("listening for the program's tools: %w", err)
	}
	defer tools.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	h := &programHost{o: o, tools: newToolHub(o.Log)}
	go h.tools.accept(ctx, tools)
	return serve(ctx, ln, o.first, 0, o.Log, h.session)
}

type programHost struct {
	o     ProgramOptions
	tools *toolHub
}

// session runs one connection: the program on a terminal, or what it asks
// of the panel's tools.
func (h *programHost) session(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReaderSize(conn, 64<<10)
	out := &frames{conn: conn}
	refuse := func(err error) {
		_ = out.send(system.ShellFrameError, []byte("racksail: "+err.Error()+"\n"))
		_ = out.send(system.ShellFrameExit, system.ShellExitCode(1))
	}
	hello, err := readHello(conn, r, h.o.hello)
	if err != nil {
		refuse(err)
		return
	}
	start, err := system.ParseProgramStart(hello.Command)
	if err != nil {
		refuse(err)
		return
	}
	if start.Mode == system.ProgramTools {
		h.tools.serve(ctx, start.Session, r, out, conn)
		return
	}
	if !hello.PTY {
		refuse(fmt.Errorf("the program runs on a terminal: %w", system.ErrInvalid))
		return
	}
	file, err := h.o.Program.executable()
	if err != nil {
		refuse(err)
		return
	}
	dir := filepath.Join(h.o.Home, h.o.Program.Dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		refuse(err)
		return
	}
	s := ProgramSession{
		Continue: start.Mode == system.ProgramContinue && h.o.Program.Left != nil && h.o.Program.Left(h.o.Home),
		Tools:    []string{h.o.Racksail, "program", "tools", "--socket", h.o.ToolsSocket, "--session", start.Session},
	}
	h.o.Log.Info("program started", "program", h.o.Program.Name, "continue", s.Continue)
	code := runPTY(ctx, r, out, "the program", linux.PTYCommand{
		Path: file, Args: h.o.Program.Args(s), Env: h.environment(hello), Dir: dir, Cols: hello.Cols, Rows: hello.Rows,
	})
	_ = out.send(system.ShellFrameExit, system.ShellExitCode(code))
}

// environment is what the program starts with.
func (h *programHost) environment(hello system.ShellHello) []string {
	term := hello.Term
	if term == "" {
		term = "xterm-256color"
	}
	lang := hello.Lang
	if lang == "" {
		lang = "C.UTF-8"
	}
	return append([]string{
		"HOME=" + h.o.Home, "USER=" + h.o.User, "LOGNAME=" + h.o.User, "SHELL=" + DefaultShell,
		"PATH=" + strings.Join(programPath, ":"), "LANG=" + lang, "TERM=" + term, "COLORTERM=truecolor",
	}, h.o.Program.Env...)
}

// toolHub joins the commands that speak to programs about the panel's
// tools to the sessions the panel opened for them, by the terminal both
// belong to.
type toolHub struct {
	log *slog.Logger

	mu   sync.Mutex
	open map[string]*toolSession
	// changed is closed, and another made, when a session opens.
	changed chan struct{}
	next    uint64
}

// toolSession is a session the panel answers tools' messages on.
type toolSession struct {
	out *frames

	mu      sync.Mutex
	clients map[uint64]net.Conn
	closed  bool
}

func newToolHub(log *slog.Logger) *toolHub {
	return &toolHub{log: log, open: map[string]*toolSession{}, changed: make(chan struct{})}
}

// How long a program waits for the panel to open its tools, which it does
// before it starts the program, and how long an answer may take to be read.
const (
	toolsWait  = 15 * time.Second
	toolsWrite = 30 * time.Second
)

// serve hands the panel what programs ask on its session and programs the
// panel's answers, until the panel closes it.
func (t *toolHub) serve(ctx context.Context, session string, r *bufio.Reader, out *frames, conn net.Conn) {
	s := &toolSession{out: out, clients: map[uint64]net.Conn{}}
	t.mu.Lock()
	if _, taken := t.open[session]; taken {
		t.mu.Unlock()
		_ = out.send(system.ShellFrameExit, system.ShellExitCode(1))
		return
	}
	t.open[session] = s
	close(t.changed)
	t.changed = make(chan struct{})
	t.mu.Unlock()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	defer func() {
		t.mu.Lock()
		delete(t.open, session)
		t.mu.Unlock()
		s.close()
	}()
	answers := bufio.NewReaderSize(&inputFrames{r: r, buf: make([]byte, system.MaxShellFrame)}, 64<<10)
	for {
		line, err := ReadLine(answers, system.MaxProgramMessage)
		if err != nil {
			return
		}
		if len(line) == 0 {
			continue
		}
		msg, err := ParseMessage(line)
		if err != nil {
			t.log.Warn("an answer from the panel's tools can't be read", "error", err)
			continue
		}
		s.answer(msg)
	}
}

// session waits for the panel to open a terminal's tools.
func (t *toolHub) session(ctx context.Context, name string) (*toolSession, uint64) {
	ctx, cancel := context.WithTimeout(ctx, toolsWait)
	defer cancel()
	for {
		t.mu.Lock()
		s, changed := t.open[name], t.changed
		if s != nil {
			t.next++
			id := t.next
			t.mu.Unlock()
			return s, id
		}
		t.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, 0
		}
	}
}

// accept takes the connections of the commands that speak to programs.
func (t *toolHub) accept(ctx context.Context, ln net.Listener) {
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go t.client(ctx, conn)
	}
}

// client hands on what one command sends: the terminal it belongs to on
// the first line, and a message on every other.
func (t *toolHub) client(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReaderSize(conn, 64<<10)
	name, err := ReadLine(r, 256)
	if err != nil {
		return
	}
	s, id := t.session(ctx, string(name))
	if s == nil || !s.join(id, conn) {
		return
	}
	defer s.leave(id)
	for {
		line, err := ReadLine(r, system.MaxProgramMessage)
		if err != nil {
			return
		}
		if len(line) == 0 {
			continue
		}
		data, err := FormatMessage(system.ProgramMessage{Client: id, Message: line})
		if err != nil {
			// What isn't JSON has no place in a message; the program's
			// side of the protocol is broken, so it starts over.
			t.log.Warn("a program's message to the panel's tools isn't JSON", "error", err)
			return
		}
		if s.out.send(system.ShellFrameOutput, data) != nil {
			return
		}
	}
}

func (s *toolSession) join(id uint64, conn net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.clients[id] = conn
	return true
}

func (s *toolSession) leave(id uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.clients, id)
}

// close ends the connections of the commands the session answered.
func (s *toolSession) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for _, c := range s.clients {
		c.Close()
	}
	s.clients = map[uint64]net.Conn{}
}

// answer writes an answer to the command that asked. One that is gone, or
// doesn't read, gets none.
func (s *toolSession) answer(m system.ProgramMessage) {
	s.mu.Lock()
	conn := s.clients[m.Client]
	s.mu.Unlock()
	if conn == nil {
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(toolsWrite))
	if _, err := conn.Write(append(slices.Clone([]byte(m.Message)), '\n')); err != nil {
		conn.Close()
	}
}

// inputFrames reads what a session's client types as a stream.
type inputFrames struct {
	r       io.Reader
	buf     []byte
	pending []byte
}

func (f *inputFrames) Read(p []byte) (int, error) {
	for len(f.pending) == 0 {
		typ, data, err := system.ReadShellFrame(f.r, f.buf)
		if err != nil {
			return 0, err
		}
		if typ == system.ShellFrameInput {
			f.pending = data
		}
	}
	n := copy(p, f.pending)
	f.pending = f.pending[n:]
	return n, nil
}

// joinTools joins a program's standard input and output to the panel's
// tools through its host, until either end goes.
func joinTools(ctx context.Context, socket, session string, stdin io.Reader, stdout io.Writer) error {
	if (system.ProgramStart{Mode: system.ProgramTools, Session: session}).Validate() != nil {
		return fmt.Errorf("--session needs the terminal's name, not %q", session)
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if _, err := io.Copy(conn, strings.NewReader(session+"\n")); err != nil {
		return err
	}
	go func() {
		_, _ = io.Copy(conn, stdin)
		// The program closes its end when it is done with the tools.
		conn.Close()
	}()
	if _, err := io.Copy(stdout, conn); err != nil && !errors.Is(err, net.ErrClosed) {
		return err
	}
	return nil
}
