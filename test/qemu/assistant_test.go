package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// terminalPanel is a panel's API as far as an assistant terminal goes. The
// file installed is there while its program is on the server.
type terminalPanel struct {
	installed string
	stop      context.CancelFunc

	// questions are what the program asks one after another before it
	// shows the link to sign in at, and never has it ask on without end.
	questions []string
	never     bool
	// ends has the program end at once, stuck show nothing until the check
	// is stopped, broken keep the terminal from getting ready, stays keep
	// something running once it is closed, and leaves keep the program on
	// the server once the terminal is removed.
	ends, stuck, broken, stays, leaves bool

	mu      sync.Mutex
	spec    map[string]any
	asked   int
	answers int
	removed bool
}

func (p *terminalPanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1")
	if path == "/ai/terminal-sessions/once" {
		p.program(w, r)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	problem := func(status int, detail string) {
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"detail":%q}`, detail)
	}
	switch r.Method + " " + path {
	case "GET /auth/setup":
		fmt.Fprint(w, `{"required":false}`)
		return
	case "POST /auth/links/use":
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "first", Path: "/", Secure: true, HttpOnly: true})
		fmt.Fprint(w, `{"signedIn":true}`)
		return
	}
	if c, err := r.Cookie("session"); err != nil || c.Value != "first" {
		problem(http.StatusUnauthorized, "sign in first")
		return
	}
	switch r.Method + " " + path {
	case "GET /modules/ai":
		fmt.Fprint(w, `{"id":"ai","state":"on"}`)
	case "POST /ai/terminals":
		var body struct{ Spec map[string]any }
		json.NewDecoder(r.Body).Decode(&body)
		p.spec = body.Spec
		os.WriteFile(p.installed, nil, 0o600)
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"id":"chg_made","state":"applied"}`)
	case "GET /ai/status":
		p.asked++
		fmt.Fprintf(w, `{"terminal":{"id":"aiterm_1","title":"Claude Code","ready":%t,"failed":%t}}`, !p.broken && p.asked > 1, p.broken)
	case "GET /ai/terminals/aiterm_1":
		fmt.Fprint(w, `{"id":"aiterm_1","status":{"phase":"failed","message":"its repository doesn't answer"}}`)
	case "POST /ai/terminal-sessions":
		fmt.Fprint(w, `{"ticket":"once","url":"/api/v1/ai/terminal-sessions/once"}`)
	case "DELETE /ai/terminals/aiterm_1":
		p.removed = true
		if !p.leaves {
			os.Remove(p.installed)
		}
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"id":"chg_gone","state":"applied"}`)
	default:
		problem(http.StatusNotFound, path)
	}
}

// program stands in for the one in the terminal.
func (p *terminalPanel) program(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie("session"); err != nil || c.Value != "first" || r.Header.Get("Origin") != "https://"+r.Host {
		http.Error(w, "sign in first", http.StatusUnauthorized)
		return
	}
	ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	show := func(text string) { ws.WriteMessage(websocket.BinaryMessage, []byte(text)) }
	if p.ends {
		show("error: unknown option '--mcp-config'\r\n")
		ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "The program ended."))
		return
	}
	if p.stuck {
		p.stop()
	}
	for i := 0; p.never || i < len(p.questions); i++ {
		if p.never {
			show("\x1b[2J\x1b[1;1HWhich\x1b[1Cone?")
		} else {
			show("\x1b[2J\x1b[1;1H" + p.questions[i])
		}
		_, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		if string(data) != `{"type":"input","data":"\r"}` {
			show("What?")
			return
		}
		p.mu.Lock()
		p.answers++
		p.mu.Unlock()
	}
	show("\x1b]8;;https://claude.ai/oauth/authorize?code=true&state=abc\x07https://claude.ai/oauth/auth\r\norize?code=true&state=abc\x1b]8;;\x07\r\nPaste code here if prompted >")
	ws.ReadMessage()
}

func TestCheckAssistantTerminal(t *testing.T) {
	stubs := map[string]string{
		"ssh": sshStub,
		"sudo": `#!/bin/sh
case "$*" in
"-n racksail console reset-password admin") echo 'https://10.0.2.15:8443/activate#rsi_once' ;;
"sh -s --"*) exec "$@" ;;
*) echo "sudo: $*: command not found" >&2; exit 1 ;;
esac
`,
		"dpkg-query": "#!/bin/sh\n[ -e \"$INSTALLED\" ] && echo 'claude-code 2.1.352-1 ii '\ntrue\n",
		"dpkg":       "#!/bin/sh\necho /usr/bin/claude\n",
		"getent":     "#!/bin/sh\necho root:x:0:0\n[ -e \"$INSTALLED\" ] && echo racksail-term-0123456789ab:x:990:990\ntrue\n",
		"ps":         "#!/bin/sh\necho 'root 100 init'\n[ -z \"$STAYS\" ] || echo 'racksail-term-0123456789ab sleep 600'\n",
	}
	check := func(t *testing.T, p *terminalPanel) (logs string, err error) {
		t.Helper()
		installStubs(t, stubs)
		logs = t.TempDir()
		p.installed = filepath.Join(t.TempDir(), "installed")
		t.Setenv("INSTALLED", p.installed)
		t.Setenv("STAYS", "")
		if p.stays {
			t.Setenv("STAYS", "yes")
		}
		srv := httptest.NewUnstartedServer(p)
		srv.Config.ErrorLog = log.New(io.Discard, "", 0)
		srv.StartTLS()
		defer srv.Close()
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		p.stop = stop
		return logs, checkAssistantTerminal(ctx, SSH{Key: "unused", Port: 22, User: "admin"}, srv.URL,
			filepath.Join(logs, "panel-password"), logs, time.Minute, time.Millisecond, 50*time.Millisecond)
	}

	p := &terminalPanel{questions: []string{"Choose the text style", "Select login method:"}}
	logs, err := check(t, p)
	if err != nil {
		t.Fatal(err)
	}
	if p.spec["program"] != "claude-code" || p.spec["acceptTerms"] != true || p.answers != 2 || !p.removed {
		t.Errorf("set up with %v, answered %d times, removed %t", p.spec, p.answers, p.removed)
	}
	there, _ := os.ReadFile(filepath.Join(logs, "assistant-terminal.txt"))
	if want := "claude-code 2.1.352-1 ii \nracksail-term-0123456789ab\n/usr/bin/claude\n"; string(there) != want {
		t.Errorf("the logs say of the server\n%s\nwant\n%s", there, want)
	}
	if shown, _ := os.ReadFile(filepath.Join(logs, "assistant-terminal-screen.txt")); !strings.Contains(string(shown), "Paste code here") {
		t.Errorf("the logs lack what the program showed: %q", shown)
	}

	for want, p := range map[string]*terminalPanel{
		"can't be set up: {\"id\":\"aiterm_1\"":                                 {broken: true},
		"ended before it offered to sign in: ":                                  {ends: true},
		"it showed \"error: unknown option '--mcp-config'\"":                    {ends: true},
		"doesn't offer to sign in; it shows \"Which one? Which one? Which one?": {never: true},
		"waiting for the program to offer to sign in: context canceled":         {stuck: true, never: true},
		"left something running:\nracksail-term-0123456789ab sleep 600":         {stays: true},
		"left something:\nclaude-code 2.1.352-1 ii":                             {leaves: true},
	} {
		if _, err := check(t, p); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the check must fail with %q: %v", want, err)
		}
	}
}

func TestLastShown(t *testing.T) {
	for shown, want := range map[string]string{
		"\x1b[?1049h\x1b[1;1H\x1b[38;5;174mWelcome\x1b[1Cto\x1b[39m\r\nit\x1b]0;title\x07 all\x1b(B\x1b7": "Welcome to it all",
		strings.Repeat("a", 700): "…" + strings.Repeat("a", 600),
	} {
		if got := lastShown([]byte(shown)); got != want {
			t.Errorf("lastShown(%q) = %q, want %q", shown, got, want)
		}
	}
}
