package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// Assistant terminals run a program its vendor publishes, the real one,
// which nothing here can stand in for: where its package puts it, whether
// it runs in the sandbox, and whether it takes the settings the panel
// starts it with.

const (
	// assistantProgram is the program the check has a terminal for.
	assistantProgram = "claude-code"
	// mostEnters is how many questions the program may ask before it offers
	// to sign in.
	mostEnters = 8
)

// signInLink is where the program sends people to sign in, which it shows
// for those whose browser it can't open.
var signInLink = regexp.MustCompile(`https://[a-z.]*claude\.(ai|com)/[^\s\x07\x1b]*oauth[^\s\x07\x1b]*`)

// terminalCodes are what a program sends a terminal beside text.
var terminalCodes = regexp.MustCompile(`\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b\[[0-?]*[ -/]*[@-~]|\x1b[ -/]*[0-~]|[\x00-\x09\x0b-\x1f]`)

// lastShown is the end of what a terminal showed, as text.
func lastShown(raw []byte) string {
	text := strings.Join(strings.Fields(string(terminalCodes.ReplaceAll(raw, []byte(" ")))), " ")
	if len(text) > 600 {
		text = "…" + text[len(text)-600:]
	}
	return text
}

// openTerminal opens the assistant terminal of whoever is signed in.
func (p *session) openTerminal(ctx context.Context) (*websocket.Conn, error) {
	var ticket struct{ URL string }
	if err := p.call(ctx, http.MethodPost, "/ai/terminal-sessions", map[string]any{"start": "new", "cols": 120, "rows": 40}, &ticket); err != nil {
		return nil, err
	}
	d := websocket.Dialer{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, Jar: p.client.Jar, HandshakeTimeout: time.Minute}
	ws, resp, err := d.DialContext(ctx, "wss"+strings.TrimPrefix(p.panel, "https")+ticket.URL, http.Header{"Origin": {p.panel}})
	if err != nil && resp != nil {
		err = fmt.Errorf("%w: %s", err, resp.Status)
	}
	return ws, err
}

// showsSignIn waits until the program in a terminal shows the link people
// sign in at, and answers what it asks before that with Enter, which takes
// what it suggests. settle is how long it shows nothing new when it waits
// for an answer. What it showed comes back with it.
func showsSignIn(ctx context.Context, ws *websocket.Conn, settle time.Duration) (shown []byte, err error) {
	type frame struct {
		data []byte
		err  error
	}
	frames := make(chan frame)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		for {
			_, data, err := ws.ReadMessage()
			select {
			case frames <- frame{data, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	quiet := time.NewTimer(settle)
	defer quiet.Stop()
	for enters := 0; ; {
		select {
		case f := <-frames:
			if shown = append(shown, f.data...); signInLink.Match(shown) {
				return shown, nil
			}
			if f.err != nil {
				return shown, fmt.Errorf("the program ended before it offered to sign in: %w; it showed %q", f.err, lastShown(shown))
			}
			quiet.Reset(settle)
		case <-quiet.C:
			if len(shown) > 0 {
				if enters++; enters > mostEnters {
					return shown, fmt.Errorf("the program doesn't offer to sign in; it shows %q", lastShown(shown))
				}
				if err := ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"input","data":"\r"}`)); err != nil {
					return shown, err
				}
			}
			quiet.Reset(settle)
		case <-ctx.Done():
			return shown, fmt.Errorf("waiting for the program to offer to sign in: %w; it shows %q", context.Cause(ctx), lastShown(shown))
		}
	}
}

// programScript says what there is on the server of assistant terminals:
// the program's package and its repository, the users they run as, and
// their directories.
const programScript = `# Lists what assistant terminals left on the server.
dpkg-query --show --showformat='${Package} ${Version} ${db:Status-Abbrev}\n' ` + assistantProgram + ` 2>/dev/null | grep ' ii *$'
ls -d /etc/apt/sources.list.d/*` + assistantProgram + `* /var/lib/racksail-term/* 2>/dev/null
getent passwd | grep '^racksail-term-' | cut -d: -f1
ps -eo user:32,rss,args | grep '^racksail-term-'
true
`

// runningScript lists what runs in assistant terminals.
const runningScript = `# Lists what runs in assistant terminals.
ps -eo user:32,args | grep '^racksail-term-'
true
`

// endsWithItsTerminal waits until nothing runs in assistant terminals any
// more, the last open one of which was closed: neither the program nor
// what it started, nor the host that ran them.
func endsWithItsTerminal(ctx context.Context, s SSH, patience, every time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	for running := []byte(nil); ; {
		out, err := s.Script(ctx, runningScript)
		if out = bytes.TrimSpace(out); err == nil {
			if len(out) == 0 {
				return nil
			}
			running = out
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, fmt.Errorf("closing the assistant terminal left something running:\n%s", running))
		case <-time.After(every):
		}
	}
}

// checkAssistantTerminal sets up an assistant terminal, which installs the
// program from its vendor and accepts the vendor's terms for it, opens it,
// and waits until the program offers to sign in, as far as it gets without
// an account of the vendor's. Then it closes the terminal, which must leave
// nothing running, and removes it, which must leave nothing of the program.
// What the program put on the server and what it showed go to logs, the
// admin's password in passwordFile, the panel is asked every so often, and
// all of it must finish within timeout.
func checkAssistantTerminal(ctx context.Context, s SSH, panel, passwordFile, logs string, timeout, every, settle time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	password := rand.Text()
	if err := os.WriteFile(passwordFile, []byte(password+"\n"), 0o600); err != nil {
		return err
	}
	p, err := signIn(ctx, s, panel, password)
	if err != nil {
		return err
	}
	if err := p.turnOn(ctx, "ai", every); err != nil {
		return err
	}
	log.Printf("setting up an assistant terminal, which installs %s", assistantProgram)
	started := time.Now()
	if err := p.change(ctx, "/ai/terminals", map[string]any{"spec": map[string]any{"program": assistantProgram, "acceptTerms": true}}, every); err != nil {
		return err
	}
	var status struct {
		Terminal *struct {
			ID, Title     string
			Ready, Failed bool
		}
	}
	for {
		if err := p.call(ctx, http.MethodGet, "/ai/status", nil, &status); err != nil {
			return err
		}
		if status.Terminal != nil && status.Terminal.Failed {
			why, err := p.send(ctx, http.MethodGet, "/ai/terminals/"+status.Terminal.ID, "application/json", nil)
			return errors.Join(fmt.Errorf("the assistant terminal can't be set up: %s", why), err)
		}
		if status.Terminal != nil && status.Terminal.Ready {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the assistant terminal doesn't get ready: %w", context.Cause(ctx))
		case <-time.After(every):
		}
	}
	log.Printf("%s is installed after %s; opening it", status.Terminal.Title, time.Since(started).Round(time.Second))
	ws, err := p.openTerminal(ctx)
	if err != nil {
		return fmt.Errorf("opening the assistant terminal: %w", err)
	}
	defer ws.Close()
	shown, err := showsSignIn(ctx, ws, settle)
	there, serr := s.Script(ctx, programScript+"dpkg --listfiles "+assistantProgram+"\n")
	err = errors.Join(err, serr,
		os.WriteFile(filepath.Join(logs, "assistant-terminal.txt"), there, 0o644),
		os.WriteFile(filepath.Join(logs, "assistant-terminal-screen.txt"), shown, 0o644))
	if err != nil {
		return err
	}
	log.Printf("%s runs in the panel's terminal and offers to sign in", status.Terminal.Title)
	ws.Close()
	if err := endsWithItsTerminal(ctx, s, 6*settle, every); err != nil {
		return err
	}
	if err := p.apply(ctx, http.MethodDelete, "/ai/terminals/"+status.Terminal.ID, nil, every); err != nil {
		return fmt.Errorf("removing the assistant terminal: %w", err)
	}
	left, err := s.Script(ctx, programScript)
	if left = bytes.TrimSpace(left); err != nil || len(left) > 0 {
		return errors.Join(err, fmt.Errorf("removing the assistant terminal left something:\n%s", left))
	}
	log.Print("nothing is left of it once it is removed")
	return nil
}
