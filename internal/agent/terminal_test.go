package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// shows reads a terminal until it shows want, closing it when that takes
// too long.
func shows(t *testing.T, con system.Console, want string) string {
	t.Helper()
	timer := time.AfterFunc(10*time.Second, func() { con.Close() })
	defer timer.Stop()
	var got strings.Builder
	buf := make([]byte, 4096)
	for !strings.Contains(got.String(), want) {
		n, err := con.Read(buf)
		got.Write(buf[:n])
		if err != nil {
			t.Fatalf("waiting for %q: %v; the terminal shows %q", want, err, got.String())
		}
	}
	return got.String()
}

// The web terminal's stream carries a shell both ways over the agent's
// HTTP API, and its size: the server's sign-in prompt, or a shell in an
// account's sandbox, never a system user's.
func TestTerminalStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	m := sim.New(sim.Options{Hostname: "term"})
	srv := NewServer(m.Backend(), "test", nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	hc := NewHTTPClient(ts.URL, ts.Client())

	con, err := hc.Terminal(ctx, TerminalInput{From: "203.0.113.9", Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	shows(t, con, "term login: ")
	if err := con.Resize(132, 43); err != nil {
		t.Fatal(err)
	}
	if _, err := con.Write([]byte("root\n")); err != nil {
		t.Fatal(err)
	}
	shows(t, con, "Password: ")
	if _, err := con.Write([]byte("secret\nwhoami\n")); err != nil {
		t.Fatal(err)
	}
	if out := shows(t, con, "root\r\n"); !strings.Contains(out, "Last login") {
		t.Errorf("after signing in the terminal shows %q", out)
	}
	if err := con.Close(); err != nil {
		t.Error(err)
	}

	// An account's shell needs its shell host, and the account's user.
	b := m.Backend()
	if err := b.Users.CreateUser(ctx, system.User{Name: "acme", UID: system.AccountUIDMin + 1, Home: system.AccountDir("acme"), Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Users.CreateUser(ctx, system.User{Name: "daemon", UID: 1, Home: "/usr/sbin", Shell: "/usr/sbin/nologin", System: true}); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Mkdir(ctx, system.AccountDir("acme"), 0o750, system.Owner{User: "acme", Group: "acme"}); err != nil {
		t.Fatal(err)
	}
	if _, err := hc.Terminal(ctx, TerminalInput{Account: "acme"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("an account without its shell host = %v", err)
	}
	if err := b.Units.WriteUnit(ctx, sim.ShellSocketUnit("acme"), []byte("[Socket]\n")); err != nil {
		t.Fatal(err)
	}
	shell, err := hc.Terminal(ctx, TerminalInput{Account: "acme", Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shell.Write([]byte("whoami\n")); err != nil {
		t.Fatal(err)
	}
	shows(t, shell, "acme\r\n")
	shell.Close()
	if err := b.Units.WriteUnit(ctx, sim.ShellSocketUnit("daemon"), []byte("[Socket]\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := hc.Terminal(ctx, TerminalInput{Account: "daemon"}); !errors.Is(err, ErrFailed) && !errors.Is(err, ErrInvalidInput) {
		t.Errorf("a system user's shell = %v", err)
	}

	// What can't be a terminal is refused before anything starts.
	for name, in := range map[string]TerminalInput{
		"a slug that climbs out":     {Account: "../etc"},
		"a folder for the prompt":    {Dir: "sites"},
		"a folder outside":           {Account: "acme", Dir: "../other"},
		"a terminal too large":       {Cols: 5000},
		"an address that isn't one":  {From: "-f root"},
		"a terminal type with space": {Term: "x y"},
	} {
		if _, err := hc.Terminal(ctx, in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s = %v", name, err)
		}
	}

	// A request that doesn't upgrade the connection gets an answer, not a
	// terminal.
	resp, err := ts.Client().Post(ts.URL+"/v1/streams/Terminal", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(data), "racksail-terminal") {
		t.Errorf("without an upgrade = %d %s", resp.StatusCode, data)
	}

	// Every attempt is in the agent's audit trail, opened or not.
	records, err := srv.Runtime().Audit().Recent(AuditFilter{Op: "streams/Terminal", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	opened, refused := 0, 0
	for _, e := range records {
		if e.Error == "" {
			opened++
		} else {
			refused++
		}
	}
	if opened != 2 || refused < 8 {
		t.Errorf("audited %d terminals opened and %d refused", opened, refused)
	}
}

// The agent's own process opens terminals the same way, without HTTP.
func TestLocalTerminal(t *testing.T) {
	ctx := context.Background()
	_, c := newLocal(t)
	con, err := c.Terminal(ctx, TerminalInput{})
	if err != nil {
		t.Fatal(err)
	}
	defer con.Close()
	shows(t, con, "agent-test login: ")
	if _, err := c.Terminal(ctx, TerminalInput{Account: "nobody"}); err == nil {
		t.Error("a terminal of an account that isn't there opened")
	}
}

// A person's program opens over the same stream, in a sandbox of the
// person's own, with a second one beside it that carries what the program
// asks of the panel's tools.
func TestProgramStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	m := sim.New(sim.Options{Hostname: "term"})
	srv := NewServer(m.Backend(), "test", nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	hc := NewHTTPClient(ts.URL, ts.Client())
	b := m.Backend()
	user, account := system.ProgramUser("0123456789ab"), system.ProgramUser("ba9876543210")
	const session = "a-terminal-of-the-test"

	if _, err := hc.Terminal(ctx, TerminalInput{Program: user, Start: system.ProgramNew, Session: session}); !errors.Is(err, ErrNotFound) {
		t.Errorf("a program that isn't set up = %v", err)
	}
	for name, uid := range map[string]int{user: 871, account: system.AccountUIDMin + 7} {
		if err := b.Users.CreateUser(ctx, system.User{Name: name, UID: uid, Home: system.ProgramHome(name), Shell: "/usr/sbin/nologin", System: true}); err != nil {
			t.Fatal(err)
		}
		if err := b.Units.WriteUnit(ctx, system.ProgramSocketUnit(name), []byte("[Socket]\n")); err != nil {
			t.Fatal(err)
		}
	}

	tools, err := hc.Terminal(ctx, TerminalInput{Program: user, Start: system.ProgramTools, Session: session})
	if err != nil {
		t.Fatal(err)
	}
	defer tools.Close()
	con, err := hc.Terminal(ctx, TerminalInput{Program: user, Start: system.ProgramContinue, Session: session, Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer con.Close()
	shows(t, con, "paste the code here: ")
	if _, err := con.Write([]byte("a-code\ntools\n")); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(tools).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var msg system.ProgramMessage
	if err := json.Unmarshal(line, &msg); err != nil || !strings.Contains(string(msg.Message), "tools/list") {
		t.Fatalf("the program asked %s, %v", line, err)
	}
	answer, _ := json.Marshal(system.ProgramMessage{Client: msg.Client, Message: json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"get_disks"}]}}`)})
	if _, err := tools.Write(append(answer, '\n')); err != nil {
		t.Fatal(err)
	}
	shows(t, con, "The panel offers 1 tools.")

	for name, in := range map[string]TerminalInput{
		"a program in an account":       {Program: user, Account: "acme", Start: system.ProgramNew, Session: session},
		"a program with a folder":       {Program: user, Dir: "sites", Start: system.ProgramNew, Session: session},
		"a user that isn't a program's": {Program: "root", Start: system.ProgramNew, Session: session},
		"a program that starts oddly":   {Program: user, Start: "sudo", Session: session},
		"a program without a terminal":  {Program: user, Start: system.ProgramNew},
		"a shell that starts new":       {Start: system.ProgramNew},
		"a shell of a program's":        {Account: "acme", Session: session},
	} {
		if _, err := hc.Terminal(ctx, in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s = %v", name, err)
		}
	}
	if _, err := hc.Terminal(ctx, TerminalInput{Program: account, Start: system.ProgramNew, Session: session}); !errors.Is(err, ErrFailed) && !errors.Is(err, ErrInvalidInput) {
		t.Errorf("a program that runs as an account's user = %v", err)
	}
}
