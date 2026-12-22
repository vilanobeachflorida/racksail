package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// kmsgWritten is what the check must write to the kernel's log.
const kmsgWritten = "<1>kernel: BUG: unable to handle page fault for address: ffff8e2e2e2e2000\n"

// kernelPanel is a panel's API as far as a warning of kernel errors goes. It
// warns once the kernel's log, the file kmsg, holds the check's line, and
// has a warning of a disk filling up all along, with its alert.
type kernelPanel struct {
	kmsg string
	// off has the monitoring module off until it's turned on.
	off bool
	// late is how many times the panel is asked about its warnings, once
	// the line is in the log, before it warns of it.
	late int
	// line is what the warning names; the line in the log when empty.
	line string
	// earlier has the panel warn of another error before the check's.
	earlier bool
	// hidden keeps the warning out of the inbox.
	hidden bool
	// refuse is the answer to a dismissal, which ignore answers without
	// clearing the warning. linger keeps the warning in the inbox once
	// dismissed, and back has it hold again from the second time the
	// panel is asked about its warnings after the dismissal.
	refuse               string
	ignore, linger, back bool
	// asking is called each time the panel is asked about its warnings
	// with the line in the log.
	asking func()

	mu       sync.Mutex
	password string
	turnedOn bool
	// asked counts the times the panel was asked about its warnings with
	// the line in the log, and since those after the dismissal.
	asked, since int
	dismissed    int
}

// state says whether the warning of kernel errors holds, and the line it
// names, which is empty when the panel has no such warning.
func (p *kernelPanel) state() (holds bool, line string) {
	line = p.line
	if line == "" {
		line = strings.TrimSuffix(strings.TrimPrefix(kmsgWritten, "<1>kernel: "), "\n")
	}
	switch cleared := p.dismissed > 0 && !p.ignore; {
	case cleared:
		return p.back && p.since > 1, line
	case p.logged() && p.asked > p.late:
		return true, line
	case p.earlier:
		return true, "watchdog: BUG: soft lockup - CPU#1 stuck for 23s! [kworker/1:2:97]"
	}
	return false, ""
}

// logged reports whether the kernel's log holds the check's line, and that
// alone.
func (p *kernelPanel) logged() bool {
	logged, _ := os.ReadFile(p.kmsg)
	return string(logged) == kmsgWritten
}

// warning is the panel's warning of kernel errors.
func (p *kernelPanel) warning(holds bool, line string) string {
	w := map[string]any{
		"id": "kernel_error", "kind": "kernel_error", "severity": "error", "scope": "server",
		"title":   "The kernel reported an error that can mean failing hardware",
		"message": "Part of the kernel crashed once.", "values": map[string]float64{"errors": 1, "oopses": 1},
		"kernel": map[string]any{"first": "2026-12-21T04:35:00Z", "latest": "2026-12-21T04:35:00Z", "line": line},
		"since":  "2026-12-21T04:35:00Z", "updated": "2026-12-21T04:35:00Z",
	}
	if !holds {
		w["cleared"], w["dismissed"] = "2026-12-21T04:40:00Z", "2026-12-21T04:40:00Z"
	}
	out, _ := json.Marshal(w)
	return string(out)
}

const (
	// diskFull is a warning the panel has all along.
	diskFull = `{"id":"disk_full:/","kind":"disk_full","severity":"warning","title":"/ is filling up","since":"2026-12-21T04:00:00Z","updated":"2026-12-21T04:35:00Z"}`
	// otherAlerts are that warning's alert, and one whose data isn't an
	// object.
	otherAlerts = `{"id":"alert:monitoring.warning.raised:1","category":"alert","severity":"warning","code":"alert","title":"/ is filling up","event":{"type":"monitoring.warning.raised","data":{"id":"disk_full:/"}}},` +
		`{"id":"alert:backup.failed","category":"alert","severity":"error","code":"alert","title":"A backup failed","event":{"type":"backup.failed","data":["kernel_error"]}}`
	// kernelAlert is the alert of the warning of kernel errors.
	kernelAlert = `{"id":"alert:monitoring.warning.raised:2","category":"alert","severity":"error","code":"alert","title":"The kernel reported an error","event":{"type":"monitoring.warning.raised","data":{"id":"kernel_error"}}}`
)

func (p *kernelPanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	problem := func(status int, detail string) {
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"detail":%q}`, detail)
	}
	what := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v1")
	switch what {
	case "GET /auth/setup":
		fmt.Fprint(w, `{"required":false}`)
		return
	case "POST /auth/links/use":
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		if body["code"] != "rsi_once" || len(body["password"]) < 10 {
			problem(http.StatusUnauthorized, "that isn't right")
			return
		}
		p.password = body["password"]
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "first", Path: "/", Secure: true, HttpOnly: true})
		fmt.Fprint(w, `{"signedIn":true}`)
		return
	}
	if c, err := r.Cookie("session"); err != nil || c.Value != "first" {
		problem(http.StatusUnauthorized, "sign in first")
		return
	}
	if p.off && !p.turnedOn && what != "GET /modules/monitoring" && what != "POST /modules/monitoring/actions/turn_on" {
		problem(http.StatusConflict, "The monitoring module is off.")
		return
	}
	switch what {
	case "GET /modules/monitoring":
		state := "on"
		if p.off && !p.turnedOn {
			state = "off"
		}
		fmt.Fprintf(w, `{"id":"monitoring","state":%q}`, state)
	case "POST /modules/monitoring/actions/turn_on":
		p.turnedOn = true
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"id":"chg_module","state":"applied"}`)
	case "GET /monitoring/warnings":
		if p.logged() {
			p.asked++
			if p.asking != nil {
				p.asking()
			}
		}
		if p.dismissed > 0 {
			p.since++
		}
		if holds, line := p.state(); line != "" {
			fmt.Fprintf(w, `{"warnings":[%s,%s]}`, diskFull, p.warning(holds, line))
			return
		}
		fmt.Fprintf(w, `{"warnings":[%s]}`, diskFull)
	case "GET /inbox":
		if holds, _ := p.state(); (holds && !p.hidden) || (p.linger && p.dismissed > 0) {
			fmt.Fprintf(w, `{"items":[%s,%s]}`, otherAlerts, kernelAlert)
			return
		}
		fmt.Fprintf(w, `{"items":[%s]}`, otherAlerts)
	case "POST /monitoring/warnings/kernel_error/dismiss":
		if p.refuse != "" {
			problem(http.StatusConflict, p.refuse)
			return
		}
		p.dismissed, p.since = p.dismissed+1, 0
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, p.warning(p.state()))
	default:
		problem(http.StatusNotFound, what)
	}
}

// kernelSudo stands in for the server's sudo: it writes the kernel's log to
// $KMSG, and makes the sign-in link the installer's admin gets.
const kernelSudo = `#!/bin/sh
case "$*" in
"-n racksail console reset-password admin")
	printf 'Open this link to choose a new password for admin. It works once, until 2026-12-22 19:30 UTC:\n\n  https://10.0.2.15:8443/activate#rsi_once\n' ;;
"-n tee /dev/kmsg") cat >>"$KMSG" ;;
*) echo "sudo: $*: command not found" >&2; exit 1 ;;
esac
`

func TestCheckKernelErrors(t *testing.T) {
	check := func(ctx context.Context, p *kernelPanel, sudo string, timeout time.Duration) (string, error) {
		p.kmsg = filepath.Join(t.TempDir(), "kmsg")
		t.Setenv("KMSG", p.kmsg)
		installStubs(t, map[string]string{"ssh": sshStub, "sudo": sudo})
		srv := httptest.NewTLSServer(p)
		defer srv.Close()
		file := filepath.Join(t.TempDir(), "panel-password")
		err := checkKernelErrors(ctx, SSH{Key: "unused", Port: 22, User: "admin"}, srv.URL, file, timeout, time.Millisecond, 10*time.Millisecond)
		kept, _ := os.ReadFile(file)
		return strings.TrimSpace(string(kept)), err
	}

	const timeout = time.Minute
	for _, p := range []*kernelPanel{{}, {off: true}, {late: 3}, {earlier: true, late: 2}} {
		kept, err := check(t.Context(), p, kernelSudo, timeout)
		if err != nil {
			t.Errorf("%+v: %v", p, err)
		}
		if logged, _ := os.ReadFile(p.kmsg); string(logged) != kmsgWritten {
			t.Errorf("the kernel's log holds %q, want %q", logged, kmsgWritten)
		}
		if p.off != p.turnedOn || p.dismissed != 1 {
			t.Errorf("the monitoring module was off %t and turned on %t, and the warning dismissed %d times", p.off, p.turnedOn, p.dismissed)
		}
		if kept != p.password {
			t.Errorf("the admin's password is %q, and %q was kept", p.password, kept)
		}
	}

	refusing := strings.Replace(kernelSudo, `cat >>"$KMSG"`, `echo 'tee: /dev/kmsg: Operation not permitted' >&2; exit 1`, 1)
	failures := []struct {
		name  string
		panel *kernelPanel
		sudo  string
		// soon stops the check after a few questions, for what never
		// happens.
		soon bool
		want string
	}{
		{"a kernel's log nobody may write to", &kernelPanel{}, refusing, false, "writing to the kernel's log: exit status 1: tee: /dev/kmsg: Operation not permitted"},
		{"a panel that doesn't warn", &kernelPanel{late: 1 << 30}, kernelSudo, true, "the panel doesn't warn of the kernel's error: context canceled"},
		{"a warning of another error", &kernelPanel{earlier: true, late: 1 << 30}, kernelSudo, true, `names "watchdog: BUG: soft lockup - CPU#1 stuck for 23s! [kworker/1:2:97]", not the line the check wrote`},
		{"a warning of another line", &kernelPanel{line: "BUG: unable to handle page fault for address: 0000000000000010"}, kernelSudo, true, `names "BUG: unable to handle page fault for address: 0000000000000010", not the line the check wrote`},
		{"a warning the inbox doesn't show", &kernelPanel{hidden: true}, kernelSudo, true, "the inbox doesn't show the warning of kernel errors: context canceled"},
		{"a dismissal the panel refuses", &kernelPanel{refuse: "Only a warning of kernel errors can be dismissed."}, kernelSudo, false, "dismissing the warning of kernel errors: POST /monitoring/warnings/kernel_error/dismiss: 409 Conflict"},
		{"a dismissal that changes nothing", &kernelPanel{ignore: true}, kernelSudo, false, "the panel answered the dismissal with the warning of kernel errors still holding"},
		{"an inbox that keeps the warning", &kernelPanel{linger: true}, kernelSudo, false, "once dismissed: the inbox shows the warning of kernel errors"},
		{"a warning that comes back", &kernelPanel{back: true}, kernelSudo, false, "10ms after the dismissal: the warning of kernel errors holds"},
	}
	for _, tc := range failures {
		ctx, stop := context.WithCancel(t.Context())
		if tc.soon {
			asked := 0
			tc.panel.asking = func() {
				if asked++; asked == 3 {
					stop()
				}
			}
		}
		if _, err := check(ctx, tc.panel, tc.sudo, timeout); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s must fail with %q: %v", tc.name, tc.want, err)
		}
		stop()
	}

	if _, err := check(t.Context(), &kernelPanel{}, kernelSudo, 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("with no time for it = %v", err)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if _, err := check(ctx, &kernelPanel{}, kernelSudo, timeout); !errors.Is(err, context.Canceled) {
		t.Errorf("once interrupted = %v", err)
	}
}

func TestKernelErrorsFlag(t *testing.T) {
	c, err := parseFlags([]string{"-iso", "a.iso", "-kernel-errors"})
	if err != nil || !c.KernelErrors {
		t.Errorf("kernel errors config = %+v, %v", c, err)
	}
	if _, err := parseFlags([]string{"-usb-image", "a.img.xz", "-kernel-errors"}); err == nil || !strings.Contains(err.Error(), "-kernel-errors") {
		t.Errorf("-usb-image with -kernel-errors = %v", err)
	}
}
