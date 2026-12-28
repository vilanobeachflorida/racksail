package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// The machine that starts from a stick, with one of its two disks plugged
// in.
func TestUSBArgs(t *testing.T) {
	m := machine("amd64", "secureboot", "virtio", 2)
	golden(t, "usb-amd64-secureboot", formatArgs(m.Binary(), m.USBArgs("work/stick.img", "/tmp/e2e/qmp", []int{0})))
}

func TestStickStart(t *testing.T) {
	disk := make([]byte, 1<<20)
	if _, err := stickStart(bytes.NewReader(disk)); err == nil {
		t.Error("a stick without partitions has a file system")
	}
	copy(disk[512:], "EFI PART")
	binary.LittleEndian.PutUint64(disk[512+72:], 2)
	binary.LittleEndian.PutUint32(disk[512+80:], 128)
	binary.LittleEndian.PutUint32(disk[512+84:], 128)
	binary.LittleEndian.PutUint64(disk[1024+32:], 100)
	if _, err := stickStart(bytes.NewReader(disk)); err == nil {
		t.Error("a stick without FAT32 has a file system")
	}
	binary.LittleEndian.PutUint64(disk[1024+128+32:], 2000)
	copy(disk[2000*512+82:], "FAT32   ")
	if at, err := stickStart(bytes.NewReader(disk)); err != nil || at != 2000*512 {
		t.Errorf("the file system starts at %d (%v)", at, err)
	}
}

// What the harness puts on a stick is what Racksail reads off one.
func TestStickSettings(t *testing.T) {
	packed, err := stickSettings("ssh-ed25519 AAAA harness")
	if err != nil {
		t.Fatal(err)
	}
	entries, cfg, err := usb.Unpack(packed)
	if err != nil || cfg.Admin != stickUser || cfg.Pool != nil || len(entries) < 10 {
		t.Errorf("read back %d entries and %+v (%v)", len(entries), cfg, err)
	}
}

// QEMU answers between reports of what happens on the machine.
func TestQMP(t *testing.T) {
	dir, err := os.MkdirTemp("", "qmp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "qmp")
	asked := make(chan string, 8)
	go func() {
		time.Sleep(50 * time.Millisecond)
		l, err := net.Listen("unix", path)
		if err != nil {
			return
		}
		defer l.Close()
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		fmt.Fprintln(conn, `{"QMP": {"version": {}, "capabilities": []}}`)
		for in := bufio.NewScanner(conn); in.Scan(); {
			asked <- in.Text()
			fmt.Fprintln(conn, `{"timestamp": {"seconds": 1}, "event": "DEVICE_DELETED", "data": {"device": "stick"}}`)
			switch {
			case strings.Contains(in.Text(), "nothing"):
				fmt.Fprintln(conn, `{"error": {"class": "DeviceNotFound", "desc": "Device 'nothing' not found"}}`)
			case strings.Contains(in.Text(), "-:99999"):
				fmt.Fprintln(conn, `{"return": "Invalid host forwarding rule 'tcp:127.0.0.1:1-:99999' (Bad guest port)\r\n"}`)
			case strings.Contains(in.Text(), "human-monitor-command"):
				fmt.Fprintln(conn, `{"return": ""}`)
			default:
				fmt.Fprintln(conn, `{"return": {}}`)
			}
		}
	}()
	q, err := DialQMP(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	if err := q.Do(t.Context(), "device_del", map[string]any{"id": "stick"}); err != nil {
		t.Error(err)
	}
	if err := q.Do(t.Context(), "device_del", map[string]any{"id": "nothing"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("an error came back as %v", err)
	}
	from, err := q.Forward(t.Context(), 62017)
	if err != nil || from == 0 {
		t.Errorf("a port was forwarded from %d (%v)", from, err)
	}
	if _, err := q.Forward(t.Context(), 99999); err == nil || err.Error() != "forwarding the port 99999: Invalid host forwarding rule 'tcp:127.0.0.1:1-:99999' (Bad guest port)" {
		t.Errorf("a port that isn't one was forwarded: %v", err)
	}
	for _, want := range []string{
		`{"execute":"qmp_capabilities"}`, `{"arguments":{"id":"stick"},"execute":"device_del"}`, `{"arguments":{"id":"nothing"},"execute":"device_del"}`,
		fmt.Sprintf(`{"arguments":{"command-line":"hostfwd_add net0 tcp:127.0.0.1:%d-:62017"},"execute":"human-monitor-command"}`, from),
	} {
		if got := <-asked; got != want {
			t.Errorf("asked %s, want %s", got, want)
		}
	}
}

func TestUSBFlags(t *testing.T) {
	c, err := parseFlags([]string{"-usb-image", "dist/racksail-1.2.3-amd64-usb.img.xz"})
	if err != nil || c.Arch != "amd64" || c.Disks != 2 || c.USBPool != "btrfs" {
		t.Errorf("%+v (%v)", c, err)
	}
	// The server's data goes on one disk, and then on a mirror of two others.
	if c, err := parseFlags([]string{"-usb-image", "a.img.xz", "-usb-pool", "zfs"}); err != nil || c.Disks != 3 || !c.compilesInMemory() {
		t.Errorf("%+v (%v)", c, err)
	}
	if c, err := parseFlags([]string{"-usb-image", "a.img.xz", "-usb-pool", "zfs", "-memory", "2048"}); err != nil || c.compilesInMemory() {
		t.Errorf("%+v (%v)", c, err)
	}
	// An earlier release's server has disks of its own beside the one with
	// its data.
	if c, err := parseFlags([]string{"-usb-image", "a.img.xz", "-usb-older", "-usb-update", "b", "-usb-media"}); err != nil || c.Disks != 4 || c.MemoryMB != 6144 || !c.USBMedia {
		t.Errorf("%+v (%v)", c, err)
	}
	if c, err := parseFlags([]string{"-usb-image", "a.img.xz", "-usb-older", "-usb-release", "dist", "-memory", "8192"}); err != nil || c.Disks != 4 || c.MemoryMB != 8192 {
		t.Errorf("%+v (%v)", c, err)
	}
	for _, args := range [][]string{
		{"-usb-image", "a.img.xz", "-iso", "a.iso"},
		{"-usb-image", "a.img.xz", "-deb", "a.deb"},
		{"-usb-image", "a.img.xz", "-pool"},
		{"-usb-image", "a.img.xz", "-usb-pool", "ntfs"},
		{"-iso", "a.iso", "-usb-update", "a"},
		{"-iso", "a.iso", "-usb-release", "dist"},
		{"-usb-image", "a.img.xz", "-usb-older"},
		{"-usb-image", "a.img.xz", "-usb-release", "dist"},
		{"-usb-image", "a.img.xz", "-usb-older", "-usb-release", "dist", "-usb-update", "b"},
		{"-usb-image", "a.img.xz", "-usb-older", "-usb-release", "dist", "-usb-media"},
		{"-usb-image", "a.img.xz", "-usb-update", "b", "-usb-media"},
	} {
		if _, err := parseFlags(args); err == nil {
			t.Errorf("%v should be refused", args)
		}
	}
}
