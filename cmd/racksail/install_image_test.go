package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/installer"
)

func TestInstallOnTheSimulatedImage(t *testing.T) {
	dir := t.TempDir()
	answers := filepath.Join(dir, "install.yaml")
	data := "format: 1\nmode: install\nhostname: web1.example.test\nnetwork: {mode: dhcp}\n" +
		"disks: {layout: mirror, devices: [/dev/vda, /dev/vdb], confirmWipe: true}\n" +
		"account: {username: admin, sshKeys: [\"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILOVCx0Utmhvafzmm0HYOckUK9zP6j0GTY3znySw9HGV admin@example.test\"]}\n" +
		"reboot: true\n"
	if err := os.WriteFile(answers, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, "install", "--sim", "--answers", answers)
	if err != nil || !strings.Contains(out, "[8/8] Unmount the new system") || !strings.Contains(out, "The server would reboot now.") {
		t.Fatalf("simulated install = %s, %v", out, err)
	}
	out, err = run(t, "install", "--sim", "--dry-run", "--answers", answers)
	if err != nil || !strings.Contains(out, "Installing would:") || !strings.Contains(out, "storage wipe /dev/vda") || strings.Contains(out, "[1/8]") {
		t.Errorf("dry run = %s, %v", out, err)
	}
	if _, err := run(t, "install", "--sim"); !errors.Is(err, errNoAnswers) {
		t.Errorf("no answers on the image: %v", err)
	}
	// At a console, the installer looks again when Enter is pressed, and
	// stops when there is nobody to press it.
	look := newInstallCommand()
	var looked strings.Builder
	look.SetIn(strings.NewReader("\n"))
	look.SetOut(&looked)
	look.SetContext(context.Background())
	m, err := installer.SimulatedImage()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := findImageAnswers(look, m.Backend(), true); !errors.Is(err, errNoAnswers) || strings.Count(looked.String(), "Press Enter to look for the answers again.") != 2 {
		t.Errorf("looking twice = %q, %v", looked.String(), err)
	}
	for in, want := range map[string]bool{"\n": true, "": false} {
		cmd := newInstallCommand()
		cmd.SetIn(strings.NewReader(in))
		cmd.SetOut(io.Discard)
		if got := waitForEnter(cmd, "Press Enter to try again."); got != want {
			t.Errorf("waitForEnter(%q) = %v", in, got)
		}
	}

	missing := filepath.Join(dir, "missing.yaml")
	if err := os.WriteFile(missing, []byte(strings.Replace(data, "/dev/vdb", "/dev/vdz", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "install", "--sim", "--answers", missing); err == nil || !strings.Contains(err.Error(), "isn't on this machine") {
		t.Errorf("a missing disk: %v", err)
	}
	restore := filepath.Join(dir, "restore.yaml")
	source := "mode: restore\nrestore:\n  destination: {type: rest, rest: {url: \"https://backups.example.test/web1\"}}\n" +
		"  secrets: {rest.password: secret}\n  key: \"ABCD-EFGH-IJKL-MNOP-QRST-UVWX\"\n"
	if err := os.WriteFile(restore, []byte(strings.Replace(data, "mode: install\n", source, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := run(t, "install", "--sim", "--answers", restore); err != nil || !strings.Contains(out, "[8/8] Unmount the new system") || !strings.Contains(out, "restores") {
		t.Errorf("restore = %s, %v", out, err)
	}
}
