package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A machine's ports are found as it starts: a port is free only until someone
// asks for one, and the harness serves files on ports of its own.
func TestStartFindsThePorts(t *testing.T) {
	installStubs(t, map[string]string{"qemu-system-x86_64": "#!/bin/sh\n"})
	m := Machine{Arch: "amd64", Firmware: "bios", Accel: "tcg", CPUs: 1, MemoryMB: 1024, DiskBus: "virtio", Disks: []string{"disk0.qcow2"}, PanelPort: 1, SSHPort: 1}
	output := filepath.Join(t.TempDir(), "qemu.txt")
	vm, err := start(context.Background(), &m, Media{}, output)
	if err != nil {
		t.Fatal(err)
	}
	if err := vm.wait(); err != nil {
		t.Fatal(err)
	}
	if m.PanelPort <= 1 || m.SSHPort <= 1 || m.PanelPort == m.SSHPort {
		t.Errorf("the panel is at port %d and SSH at %d", m.PanelPort, m.SSHPort)
	}
	ran, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("hostfwd=tcp:127.0.0.1:%d-:8443,hostfwd=tcp:127.0.0.1:%d-:22", m.PanelPort, m.SSHPort)
	if !strings.Contains(string(ran), want+" ") {
		t.Errorf("QEMU must forward the ports found (%s): %s", want, ran)
	}

	// Other servers reach one whose panel they join at one more port.
	m.Hub = true
	if vm, err = start(context.Background(), &m, Media{}, output); err != nil {
		t.Fatal(err)
	}
	if err := vm.wait(); err != nil {
		t.Fatal(err)
	}
	if ran, err = os.ReadFile(output); err != nil {
		t.Fatal(err)
	}
	want = fmt.Sprintf("hostfwd=tcp:127.0.0.1:%d-:8443,hostfwd=tcp:127.0.0.1:%d-:22,hostfwd=tcp:127.0.0.1:%d-:8444 ", m.PanelPort, m.SSHPort, m.HubPort)
	if m.HubPort == 0 || m.HubPort == m.PanelPort || m.HubPort == m.SSHPort || !strings.Contains(string(ran), want) {
		t.Errorf("QEMU must forward the ports found (%s): %s", want, ran)
	}

	// And other machines its mail server at ports of its own.
	m.Hub, m.Forwards = false, map[int]int{993: 0, 25: 0}
	if vm, err = start(context.Background(), &m, Media{}, output); err != nil {
		t.Fatal(err)
	}
	if err := vm.wait(); err != nil {
		t.Fatal(err)
	}
	if ran, err = os.ReadFile(output); err != nil {
		t.Fatal(err)
	}
	want = fmt.Sprintf(":%d-:22,hostfwd=tcp:127.0.0.1:%d-:25,hostfwd=tcp:127.0.0.1:%d-:993 ", m.SSHPort, m.Forwards[25], m.Forwards[993])
	if m.Forwards[25] == 0 || m.Forwards[25] == m.Forwards[993] || !strings.Contains(string(ran), want) {
		t.Errorf("QEMU must forward the ports found (%s): %s", want, ran)
	}
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", m.Forwards[25]))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	conn, err := m.dial(context.Background(), 25)
	if err != nil {
		t.Fatalf("connecting to the guest's port 25: %v", err)
	}
	conn.Close()
	if _, err := m.dial(context.Background(), 587); err == nil || !strings.Contains(err.Error(), "587 isn't forwarded") {
		t.Errorf("connecting to a port that isn't forwarded: %v", err)
	}
}

// What waits for the server gives up as soon as QEMU has stopped, and says
// why it did.
func TestNothingWaitsForAStoppedMachine(t *testing.T) {
	installStubs(t, map[string]string{"ssh": "#!/bin/sh\necho 'Connection refused' >&2\nexit 255\n"})
	output := filepath.Join(t.TempDir(), "qemu.txt")
	vm, err := startArgs(context.Background(), "sh", []string{"-c", "echo 'the port is taken' >&2; exit 1"}, output)
	if err != nil {
		t.Fatal(err)
	}
	ctx, over := vm.while(context.Background())
	defer over()
	for what, err := range map[string]error{
		"the panel": WaitForPanel(ctx, "https://127.0.0.1:1", time.Hour),
		"SSH":       SSH{}.Wait(ctx, time.Hour),
	} {
		if err == nil || !strings.Contains(err.Error(), "QEMU stopped: exit status 1\n") || !strings.HasSuffix(err.Error(), "the port is taken") {
			t.Errorf("waiting for %s must end with what QEMU said: %v", what, err)
		}
	}

	// A server can also turn itself off, and a run end before its machine.
	if vm, err = startArgs(context.Background(), "true", nil, output); err != nil {
		t.Fatal(err)
	}
	ctx, over = vm.while(context.Background())
	defer over()
	<-ctx.Done()
	if err := context.Cause(ctx); !strings.HasPrefix(err.Error(), "QEMU stopped: the server turned itself off") {
		t.Errorf("a server that turned itself off: %v", err)
	}
	if vm, err = startArgs(context.Background(), "sleep", []string{"60"}, output); err != nil {
		t.Fatal(err)
	}
	defer vm.stop()
	ctx, over = vm.while(context.Background())
	over()
	if err := context.Cause(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("a run that is over: %v", err)
	}
}
