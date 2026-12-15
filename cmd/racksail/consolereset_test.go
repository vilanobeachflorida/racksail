package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/installer"
)

// An admin the installer made with only SSH keys gets their first panel
// password from a shell: the command leaves the panel the request the
// console's menu leaves, and writes the link the panel answers with, whole.
func TestResetPasswordFromAShell(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	cfg, err := config.Dev(dir, config.DevAddresses{Panel: "127.0.0.1:0", EdgeHTTP: "127.0.0.1:0", EdgeHTTPS: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := newDevServer(ctx, cfg, dir, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close(context.Background())
	answers := filepath.Join(dir, "installer-admin.json")
	raw, _ := json.Marshal(identity.InstallerAccount{Username: "root2", SSHKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGFw7LvwMxHf0FpGF5oxM8D5Gd+wMx3sVQyBO9g0R4e7 admin@laptop"}})
	if err := os.WriteFile(answers, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := d.core.identity.Bootstrap(ctx, answers); err != nil || code != "" {
		t.Fatalf("bootstrap = %q, %v", code, err)
	}
	d.core.serveConsoleRequests(ctx)
	for deadline := time.Now().Add(5 * time.Second); !d.core.consoleRequests.State().Serving; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the panel doesn't serve the console's requests")
		}
	}
	con := &installer.Console{
		Backend: d.machine.Backend(), Listen: "[::]:8443",
		Requests: installer.Requests{Dir: filepath.Join(cfg.Paths.State, installer.RequestsDir), Poll: 10 * time.Millisecond},
	}
	var out bytes.Buffer
	if err := resetPanelPassword(ctx, &out, con, "sam", "root2", false); err != nil {
		t.Fatal(err)
	}
	said, link, _ := strings.Cut(out.String(), "\n\n  ")
	link = strings.TrimSuffix(link, "\n")
	if !strings.HasPrefix(said, "Open this link to choose a new password for root2. It works once, until ") || !strings.HasPrefix(link, "https://") {
		t.Fatalf("out = %q", out.String())
	}
	_, code, _ := strings.Cut(link, "/activate#")
	info, err := d.core.identity.LookupLink(ctx, code, auth.Client{IP: "203.0.113.7"})
	if err != nil || info.Username != "root2" || info.Purpose != identity.InviteReset {
		t.Errorf("the link = %+v, %v", info, err)
	}
	// What the panel says of a user it doesn't have is the command's error.
	if err := resetPanelPassword(ctx, io.Discard, con, "sam", "nobody", false); err == nil || !strings.Contains(err.Error(), "no user nobody") {
		t.Errorf("an unknown user = %v", err)
	}
}

// Someone other than root can't leave the panel a request, and nobody
// answers one when the panel doesn't run: each failure says what to do.
func TestResetPasswordFromAShellSaysWhatToDo(t *testing.T) {
	if os.Geteuid() != 0 {
		closed := t.TempDir()
		if err := os.Chmod(closed, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
		con := &installer.Console{Requests: installer.Requests{Dir: closed}}
		if err := resetPanelPassword(context.Background(), io.Discard, con, "sam", "ada", false); err == nil || !strings.Contains(err.Error(), "run it with sudo") {
			t.Errorf("without root = %v", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	con := &installer.Console{Requests: installer.Requests{Dir: t.TempDir(), Poll: 10 * time.Millisecond}}
	if err := resetPanelPassword(ctx, io.Discard, con, "sam", "ada", false); err == nil || !strings.Contains(err.Error(), "racksail motd") {
		t.Errorf("without a panel = %v", err)
	}
	// A panel that never served the console's requests hasn't made their
	// directory.
	con = &installer.Console{Requests: installer.Requests{Dir: filepath.Join(t.TempDir(), "console-requests")}}
	if err := resetPanelPassword(context.Background(), io.Discard, con, "sam", "ada", false); err == nil || !strings.Contains(err.Error(), "racksail motd") {
		t.Errorf("before the panel ever served = %v", err)
	}
	if _, err := run(t, "console", "reset-password"); err == nil || !strings.Contains(err.Error(), "accepts 1 arg") {
		t.Errorf("without a username = %v", err)
	}
}

// The panel's audit log names the admin sudo ran the command for, or else
// whoever ran it.
func TestShellLogin(t *testing.T) {
	sudo := func(name string) string {
		if name == "SUDO_USER" {
			return "sam"
		}
		return ""
	}
	if got := shellLogin(sudo); got != "sam" {
		t.Errorf("under sudo = %q", got)
	}
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	if got := shellLogin(func(string) string { return "" }); got != me.Username {
		t.Errorf("without sudo = %q, want %q", got, me.Username)
	}
}
