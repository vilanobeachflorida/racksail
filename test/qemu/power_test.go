package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"errors"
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
)

// powerPanel is a panel's API as far as trusting its certificate and
// restarting its server go. The server's boot ID is in the file boot, and
// off is closed once the server is off.
type powerPanel struct {
	boot string
	off  chan struct{}
	stop context.CancelFunc

	// names and uncovered are what the authority vouches for and what not,
	// and certified what the panel's certificate is for: names, when empty.
	// file is what is downloaded in place of the authority's certificate.
	names, uncovered, certified []string
	file                        string
	// notNow are what the panel refuses to restart the server for, one after
	// another.
	notNow []string
	// refuse is the answer to a restart, and failed why it fails later.
	refuse, failed string
	// stays has the server not restart, runs has it not turn off, and
	// forgets has the panel not know who was signed in after the restart.
	stays, runs, forgets bool

	mu        sync.Mutex
	ca        *testAuthority
	asked     []string
	restarted bool
}

func (p *powerPanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	problem := func(status int, code, detail string) {
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"code":%q,"detail":%q}`, code, detail)
	}
	switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v1") {
	case "GET /health":
		fmt.Fprint(w, `{"status":"ok"}`)
		return
	case "GET /edge/authority/file":
		if p.file != "" {
			fmt.Fprint(w, p.file)
			return
		}
		pem.Encode(w, &pem.Block{Type: "CERTIFICATE", Bytes: p.ca.cert.Raw})
		return
	case "GET /auth/setup":
		fmt.Fprint(w, `{"required":false}`)
		return
	case "POST /auth/links/use":
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "first", Path: "/", Secure: true, HttpOnly: true})
		fmt.Fprint(w, `{"signedIn":true}`)
		return
	}
	if c, err := r.Cookie("session"); err != nil || c.Value != "first" || p.restarted && p.forgets {
		problem(http.StatusUnauthorized, "auth.required", "sign in first")
		return
	}
	switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v1") {
	case "GET /session":
		fmt.Fprint(w, `{"user":{"username":"admin"}}`)
	case "GET /edge/authority":
		json.NewEncoder(w).Encode(map[string][]string{"names": p.names, "uncovered": p.uncovered})
	case "GET /core/server":
		fmt.Fprint(w, `{"items":[{"id":"server_1"}]}`)
	case "POST /core/server/server_1/actions/restart":
		if len(p.notNow) > 0 {
			code := p.notNow[0]
			p.notNow = p.notNow[1:]
			problem(http.StatusConflict, code, "Not now.")
			return
		}
		if p.refuse != "" {
			problem(http.StatusConflict, "usb.no_stick", p.refuse)
			return
		}
		p.asked = append(p.asked, "restart")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"id":"chg_restart","state":"planned"}`)
	case "GET /changesets/chg_restart":
		if p.failed != "" {
			fmt.Fprintf(w, `{"id":"chg_restart","state":"failed","error":%q}`, p.failed)
			return
		}
		if p.stays {
			p.stop()
			return
		}
		p.restarted = true
		os.WriteFile(p.boot, []byte("second\n"), 0o600)
		fmt.Fprint(w, `{"id":"chg_restart","state":"applied"}`)
	case "POST /core/server/server_1/actions/shut_down":
		p.asked = append(p.asked, "shut_down")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"id":"chg_off","state":"applying"}`)
	case "GET /changesets/chg_off":
		// The server is gone before it answers, and what waits for it ends
		// with it.
		if !p.runs {
			close(p.off)
		}
		p.stop()
		panic(http.ErrAbortHandler)
	default:
		problem(http.StatusNotFound, "api.not_found", r.URL.Path)
	}
}

// checkPowerOf runs the check against a panel.
func checkPowerOf(t *testing.T, p *powerPanel) error {
	t.Helper()
	installStubs(t, map[string]string{"ssh": sshStub, "sudo": poolSudo, "cat": "#!/bin/sh\nexec /bin/cat \"$BOOT\"\n"})
	dir := t.TempDir()
	p.boot, p.off, p.ca = filepath.Join(dir, "boot_id"), make(chan struct{}), newTestAuthority(t)
	t.Setenv("BOOT", p.boot)
	if err := os.WriteFile(p.boot, []byte("first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p.names == nil {
		p.names = []string{"localhost", "127.0.0.1", "racksail.example.test", "racksail.local", guestAddress}
	}
	if p.certified == nil {
		p.certified = p.names
	}
	srv := httptest.NewUnstartedServer(p)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{p.ca.issue(t, p.certified...)}}
	// It says so when a device turns its certificate down.
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	p.stop = stop
	file := filepath.Join(dir, "panel-password")
	err := checkPower(ctx, SSH{Key: "unused", Port: 22, User: "admin"}, srv.URL, file, p.off, time.Minute, time.Millisecond)
	if kept, _ := os.ReadFile(file); len(strings.TrimSpace(string(kept))) < 20 {
		t.Errorf("the admin's password isn't in the file: %q", kept)
	}
	return err
}

func TestCheckPower(t *testing.T) {
	for name, p := range map[string]*powerPanel{"at once": {}, "once the panel does it": {notNow: append([]string{notNow[0]}, notNow...)}} {
		if err := checkPowerOf(t, p); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got := strings.Join(p.asked, " "); got != "restart shut_down" {
			t.Errorf("%s: the panel was asked for %q", name, got)
		}
	}

	names := []string{"127.0.0.1", "racksail.local", guestAddress}
	for want, p := range map[string]*powerPanel{
		"can't open the panel at racksail.local": {names: names, certified: []string{"127.0.0.1", guestAddress}},
		"one of which is 10.0.2.15":              {names: names[:2]},
		`it leaves out ["media"]`:                {names: names, uncovered: []string{"media"}},
		"has no certificate: <html>":             {file: "<html>"},
		"restarting the server from the panel: ": {refuse: "Its stick isn't plugged in."},
		"the change is failed: systemd is busy":  {failed: "systemd is busy"},
		"the server doesn't restart":             {stays: true},
		"whoever was signed in isn't any more":   {forgets: true},
		"the server doesn't turn off":            {runs: true},
	} {
		if err := checkPowerOf(t, p); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the check must fail with %q: %v", want, err)
		}
	}

	// Another server's authority vouches for nothing here.
	other := newTestAuthority(t)
	err := checkPowerOf(t, &powerPanel{file: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: other.cert.Raw}))})
	if unknown := (*tls.CertificateVerificationError)(nil); !errors.As(err, &unknown) {
		t.Errorf("a device that trusts another authority opens the panel: %v", err)
	}
}

func TestPowerFlag(t *testing.T) {
	c, err := parseFlags([]string{"-iso", "racksail-1.2.3-amd64.iso", "-power"})
	if err != nil || !c.Power {
		t.Errorf("-power = %+v, %v", c.Power, err)
	}
	for args, want := range map[string]string{
		"-usb-image racksail-1.2.3-amd64-usb.img.xz -power":                       "-power",
		"-iso racksail-1.2.3-amd64.iso -power -keep":                              "nothing for -keep",
		"-cloud-image debian-13-amd64.qcow2 -binary racksail -lose-server -power": "-power",
	} {
		if _, err := parseFlags(strings.Fields(args)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s must fail with %q: %v", args, want, err)
		}
	}
}
