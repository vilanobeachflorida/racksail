package sim

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The simulated server's terminals run a small shell of its own over the
// simulated files, so the web terminal works in development and in tests:
// the root terminal starts at a sign-in prompt that takes root with any
// password, and an account's terminal is a shell as the account's user in
// its directory, once its shell host's socket unit is there.

type simTerminals struct{ m *Machine }

// ShellSocketUnit is the socket unit of an account's shell host, which
// the simulated server looks for before it opens an account's terminal.
func ShellSocketUnit(slug string) string { return "racksail-shell-" + slug + ".socket" }

func (t simTerminals) Root(ctx context.Context, opts system.TerminalOptions) (system.Console, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	m := t.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	err := m.record("terminals", "root", opts.From)
	host := m.hostname
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	cols, rows := opts.Size()
	sh := newSimTerminal(m, simTerminalOptions{host: host, root: "/", cols: cols, rows: rows})
	sh.write("\r\nDebian GNU/Linux 13 " + host + " pts/0\r\n\r\n")
	sh.prompt()
	return sh, nil
}

func (t simTerminals) Account(ctx context.Context, slug string, opts system.TerminalOptions) (system.Console, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	if !system.ValidAccountSlug(slug) {
		return nil, invalid("account %q", slug)
	}
	m := t.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	_, hasUnit := m.unitFile(ShellSocketUnit(slug))
	_, hasUser := m.users[slug]
	host := m.hostname
	var err error
	if hasUnit && hasUser {
		err = m.record("terminals", "account", slug)
	}
	m.mu.Unlock()
	switch {
	case !hasUnit || !hasUser:
		return nil, notFound("the shell host of " + slug)
	case err != nil:
		return nil, err
	}
	home := system.AccountDir(slug)
	cwd := home
	if opts.Dir != "" {
		if dir, err := system.CleanTreeName(opts.Dir); err == nil {
			if info, err := (simFiles{m}).Beneath(home).Stat(ctx, path.Join(home, dir)); err == nil && info.IsDir() {
				cwd = path.Join(home, dir)
			}
		}
	}
	cols, rows := opts.Size()
	sh := newSimTerminal(m, simTerminalOptions{host: host, root: home, user: slug, home: home, cwd: cwd, cols: cols, rows: rows})
	sh.prompt()
	return sh, nil
}

type simTerminalOptions struct {
	host string
	// root is what the shell may reach: / for root, an account's
	// directory for its shell.
	root string
	// user is who the shell runs as; empty while the sign-in prompt
	// waits for a name.
	user       string
	home, cwd  string
	cols, rows int
}

// simTerminal is a terminal running the simulated shell.
type simTerminal struct {
	m    *Machine
	opts simTerminalOptions

	mu     sync.Mutex
	cond   *sync.Cond
	out    bytes.Buffer
	closed bool
	line   []byte
	// stage is where the sign-in is: asking for a name, for the
	// password, or done.
	stage int
	name  string
	// program is a person's program, which runs instead of the shell,
	// busy whether it is answering a line, and ahead the lines typed
	// meanwhile.
	program *simProgram
	busy    bool
	ahead   []string
}

const (
	stageName = iota
	stagePassword
	stageShell
)

func newSimTerminal(m *Machine, opts simTerminalOptions) *simTerminal {
	sh := &simTerminal{m: m, opts: opts, stage: stageShell}
	if opts.user == "" {
		sh.stage = stageName
	}
	sh.cond = sync.NewCond(&sh.mu)
	return sh
}

// write queues output. The caller doesn't hold sh.mu.
func (sh *simTerminal) write(s string) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	sh.emit(s)
}

// emit queues output; the caller holds sh.mu.
func (sh *simTerminal) emit(s string) {
	if sh.closed {
		return
	}
	sh.out.WriteString(s)
	sh.cond.Broadcast()
}

func (sh *simTerminal) prompt() {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	sh.showPrompt()
}

// showPrompt shows what the shell waits for; the caller holds sh.mu.
func (sh *simTerminal) showPrompt() {
	if sh.program != nil {
		if !sh.busy {
			sh.emit(sh.program.prompt())
		}
		return
	}
	switch sh.stage {
	case stageName:
		sh.emit(sh.opts.host + " login: ")
	case stagePassword:
		sh.emit("Password: ")
	default:
		where := sh.opts.cwd
		if where == sh.opts.home {
			where = "~"
		} else if rest, ok := strings.CutPrefix(where, sh.opts.home+"/"); ok {
			where = "~/" + rest
		}
		mark := "$"
		if sh.opts.user == "root" {
			mark = "#"
		}
		sh.emit(fmt.Sprintf("%s@%s:%s%s ", sh.opts.user, sh.opts.host, where, mark))
	}
}

// Read implements io.Reader.
func (sh *simTerminal) Read(p []byte) (int, error) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	for sh.out.Len() == 0 && !sh.closed {
		sh.cond.Wait()
	}
	if sh.out.Len() == 0 {
		return 0, io.EOF
	}
	return sh.out.Read(p)
}

// Write takes what is typed, as a terminal's line discipline would.
func (sh *simTerminal) Write(p []byte) (int, error) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.closed {
		return 0, io.ErrClosedPipe
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case c == '\r' || c == '\n':
			if c == '\n' && i > 0 && p[i-1] == '\r' {
				continue
			}
			line := string(sh.line)
			sh.line = sh.line[:0]
			sh.emit("\r\n")
			sh.enter(line)
			if sh.closed {
				return len(p), nil
			}
			sh.showPrompt()
		case c == 0x7f || c == '\b':
			if len(sh.line) > 0 {
				sh.line = sh.line[:len(sh.line)-1]
				if sh.stage != stagePassword {
					sh.emit("\b \b")
				}
			}
		case c == 0x03:
			sh.line = sh.line[:0]
			sh.emit("^C\r\n")
			sh.showPrompt()
		case c == 0x04:
			if len(sh.line) == 0 && sh.stage == stageShell {
				sh.emit("logout\r\n")
				sh.finish()
				return len(p), nil
			}
		case c == 0x1b:
			// Escape sequences, such as the arrow keys, move nothing here.
			for i+1 < len(p) && (p[i+1] == '[' || p[i+1] == 'O' || p[i+1] >= '0' && p[i+1] <= '9' || p[i+1] == ';') {
				i++
			}
			if i+1 < len(p) {
				i++
			}
		case c >= 0x20:
			sh.line = append(sh.line, c)
			if sh.stage != stagePassword {
				sh.emit(string(c))
			}
		}
	}
	return len(p), nil
}

// enter acts on a line; the caller holds sh.mu.
func (sh *simTerminal) enter(line string) {
	if sh.program != nil {
		sh.answer(line)
		return
	}
	switch sh.stage {
	case stageName:
		sh.name = strings.TrimSpace(line)
		if sh.name != "" {
			sh.stage = stagePassword
		}
		return
	case stagePassword:
		if sh.name == "root" && line != "" {
			sh.stage = stageShell
			sh.opts.user, sh.opts.home, sh.opts.cwd = "root", "/root", "/root"
			sh.emit("Last login: " + sh.m.now().Format(time.ANSIC) + " from the panel\r\n")
			return
		}
		time.Sleep(10 * time.Millisecond)
		sh.emit("\r\nLogin incorrect\r\n")
		sh.stage, sh.name = stageName, ""
		return
	}
	sh.run(strings.Fields(line))
}

// answer has the person's program answer a line, beside the terminal, as
// it may wait for the panel, and then those typed meanwhile; the caller
// holds sh.mu.
func (sh *simTerminal) answer(line string) {
	sh.ahead = append(sh.ahead, line)
	if sh.busy {
		return
	}
	sh.busy = true
	go func() {
		sh.mu.Lock()
		defer sh.mu.Unlock()
		for len(sh.ahead) > 0 {
			line := sh.ahead[0]
			sh.ahead = sh.ahead[1:]
			sh.mu.Unlock()
			var said strings.Builder
			ended := sh.program.run(line, func(format string, a ...any) { fmt.Fprintf(&said, format, a...) })
			sh.mu.Lock()
			if sh.closed {
				return
			}
			sh.emit(strings.ReplaceAll(said.String(), "\n", "\r\n"))
			if ended {
				sh.finish()
				return
			}
			if len(sh.ahead) > 0 {
				sh.emit(sh.program.prompt())
			}
		}
		sh.busy = false
		sh.showPrompt()
	}()
}

// files is what the shell reads through: never above its root, and never
// through a link.
func (sh *simTerminal) files() system.Files {
	if sh.opts.root == "/" {
		return simFiles{sh.m}
	}
	return (simFiles{sh.m}).Beneath(sh.opts.root)
}

// resolve turns what was typed into a path within the shell's root.
func (sh *simTerminal) resolve(arg string) (string, bool) {
	switch {
	case arg == "" || arg == "~":
		return sh.opts.home, true
	case strings.HasPrefix(arg, "~/"):
		arg = path.Join(sh.opts.home, arg[2:])
	case !path.IsAbs(arg):
		arg = path.Join(sh.opts.cwd, arg)
	}
	p := path.Clean(arg)
	if sh.opts.root != "/" && p != sh.opts.root && !strings.HasPrefix(p, sh.opts.root+"/") {
		return "", false
	}
	return p, true
}

// run runs a command; the caller holds sh.mu, which the machine's files
// don't need.
func (sh *simTerminal) run(args []string) {
	if len(args) == 0 {
		return
	}
	ctx := context.Background()
	out := func(format string, a ...any) { sh.emit(strings.ReplaceAll(fmt.Sprintf(format, a...), "\n", "\r\n")) }
	switch args[0] {
	case "exit", "logout":
		sh.finish()
	case "pwd":
		out("%s\n", sh.opts.cwd)
	case "whoami":
		out("%s\n", sh.opts.user)
	case "hostname":
		out("%s\n", sh.opts.host)
	case "date":
		out("%s\n", sh.m.now().Format("Mon Jan  2 15:04:05 MST 2006"))
	case "clear":
		sh.emit("\x1b[H\x1b[2J")
	case "echo":
		out("%s\n", strings.Join(args[1:], " "))
	case "help":
		out("This simulated shell knows cd, ls, cat, pwd, echo, whoami, hostname, date, clear and exit.\n")
	case "cd":
		target := ""
		if len(args) > 1 {
			target = args[1]
		}
		p, ok := sh.resolve(target)
		if !ok {
			out("cd: %s: Permission denied\n", target)
			return
		}
		info, err := sh.files().Stat(ctx, p)
		switch {
		case err != nil:
			out("cd: %s: No such file or directory\n", target)
		case !info.IsDir():
			out("cd: %s: Not a directory\n", target)
		default:
			sh.opts.cwd = p
		}
	case "ls":
		all := false
		var dirs []string
		for _, a := range args[1:] {
			if strings.HasPrefix(a, "-") {
				all = all || strings.Contains(a, "a")
				continue
			}
			dirs = append(dirs, a)
		}
		if len(dirs) == 0 {
			dirs = []string{"."}
		}
		for _, d := range dirs {
			p, ok := sh.resolve(d)
			if !ok {
				out("ls: cannot open directory '%s': Permission denied\n", d)
				continue
			}
			entries, err := sh.files().ReadDir(ctx, p)
			if err != nil {
				out("ls: cannot access '%s': No such file or directory\n", d)
				continue
			}
			var names []string
			for _, e := range entries {
				name := path.Base(e.Path)
				if !all && strings.HasPrefix(name, ".") {
					continue
				}
				if e.IsDir() {
					name += "/"
				}
				names = append(names, name)
			}
			sort.Strings(names)
			if len(names) > 0 {
				out("%s\n", strings.Join(names, "  "))
			}
		}
	case "cat":
		for _, f := range args[1:] {
			p, ok := sh.resolve(f)
			if !ok {
				out("cat: %s: Permission denied\n", f)
				continue
			}
			data, err := sh.files().ReadFile(ctx, p, 1<<20)
			if err != nil {
				out("cat: %s: No such file or directory\n", f)
				continue
			}
			sh.emit(strings.ReplaceAll(string(data), "\n", "\r\n"))
		}
	default:
		if slices.Contains([]string{"sudo", "su"}, args[0]) && sh.opts.user != "root" {
			out("%s: you can't become another user here\n", args[0])
			return
		}
		out("%s: command not found\n", args[0])
	}
}

// finish ends the shell; the caller holds sh.mu.
func (sh *simTerminal) finish() {
	sh.closed = true
	sh.cond.Broadcast()
}

// Resize implements system.Console.
func (sh *simTerminal) Resize(cols, rows int) error {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	sh.opts.cols, sh.opts.rows = cols, rows
	return nil
}

// Close implements io.Closer.
func (sh *simTerminal) Close() error {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	sh.finish()
	return nil
}
