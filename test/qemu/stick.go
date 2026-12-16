package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// stickUser is the login that administers the server a stick starts, as
// the stick's settings say.
const stickUser = "admin"

// WriteStick writes the image for USB sticks to a file of sizeGB, as an
// image writer does to a stick, and puts on it what someone could from any
// other computer: GRUB settings that use the serial console, which the
// harness reads, and the settings of a server whose administrator signs in
// with sshKey.
func WriteStick(ctx context.Context, image, stick string, sizeGB int, sshKey string) error {
	out, err := os.Create(stick)
	if err != nil {
		return err
	}
	var problems bytes.Buffer
	cmd := exec.CommandContext(ctx, "xz", "--decompress", "--stdout", image)
	cmd.Stdout, cmd.Stderr = out, &problems
	if err := cmd.Run(); err != nil {
		out.Close()
		return fmt.Errorf("unpacking %s: %w: %s", image, err, problems.Bytes())
	}
	if err := errors.Join(out.Truncate(int64(sizeGB)<<30), out.Close()); err != nil {
		return err
	}
	settings, err := stickSettings(sshKey)
	if err != nil {
		return err
	}
	return PutOnStick(ctx, stick, map[string][]byte{grubLocal: []byte(serialMenu), "settings/" + usb.Named(1, settings): settings})
}

// serialMenu has GRUB and Linux use the serial console, which the harness
// reads, as anyone can change a stick's menu with the file grubLocal.
const (
	grubLocal  = "boot/grub/local.cfg"
	serialMenu = "set extra=\"console=tty0 console=ttyS0,115200n8\"\nserial --unit=0 --speed=115200\nterminal_output console serial\nset timeout=1\n"
)

// emptyStick makes a stick with nothing on it.
func emptyStick(stick string, sizeGB int) error {
	f, err := os.Create(stick)
	if err != nil {
		return err
	}
	return errors.Join(f.Truncate(int64(sizeGB)<<30), f.Close())
}

// stickSettings are the settings of a server that has nothing but an
// administrator yet.
func stickSettings(sshKey string) ([]byte, error) {
	cfg, err := usb.Config{Admin: stickUser}.Encode()
	if err != nil {
		return nil, err
	}
	const accounts = "/etc/racksail-usb/accounts/"
	home := "/home/" + stickUser
	file := func(p string, mode fs.FileMode, data string) usb.Entry {
		return usb.Entry{Path: p, Mode: mode, Data: []byte(data)}
	}
	entries := []usb.Entry{
		file("/etc/hostname", 0o644, "racksail-usb\n"),
		file("/etc/hosts", 0o644, "127.0.0.1\tlocalhost\n127.0.1.1\tracksail-usb\n::1\tlocalhost\n"),
		file(usb.ConfigFile, 0o644, string(cfg)),
		file(accounts+"group", 0o600, stickUser+":x:1000:\nsudo:x:27:"+stickUser+"\nadm:x:4:"+stickUser+"\n"),
		file(accounts+"gshadow", 0o600, stickUser+":!::\n"),
		file(accounts+"passwd", 0o600, stickUser+":x:1000:1000:Admin:"+home+":/bin/bash\n"),
		file(accounts+"shadow", 0o600, stickUser+":*:20000:0:99999:7:::\n"),
		file("/etc/sudoers.d/racksail-admin", 0o440, stickUser+" ALL=(ALL) NOPASSWD: ALL\n"),
		{Path: home, Mode: fs.ModeDir | 0o700, UID: 1000, GID: 1000},
		{Path: home + "/.ssh", Mode: fs.ModeDir | 0o700, UID: 1000, GID: 1000},
		{Path: home + "/.ssh/authorized_keys", Mode: 0o600, UID: 1000, GID: 1000, Data: []byte(sshKey + "\n")},
	}
	for _, e := range entries {
		if !usb.Kept(e.Path, stickUser) {
			return nil, fmt.Errorf("a stick doesn't keep %s", e.Path)
		}
	}
	return usb.Pack(entries)
}

// PutOnStick puts files on a stick that isn't in any machine, by their
// paths on it.
func PutOnStick(ctx context.Context, stick string, files map[string][]byte) error {
	f, err := os.Open(stick)
	if err != nil {
		return err
	}
	at, err := stickStart(f)
	f.Close()
	if err != nil {
		return fmt.Errorf("%s: %w", stick, err)
	}
	dir, err := os.MkdirTemp(filepath.Dir(stick), "stick-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	drive := fmt.Sprintf("%s@@%d", stick, at)
	for name, data := range files {
		src := filepath.Join(dir, "file")
		if err := os.WriteFile(src, data, 0o644); err != nil {
			return err
		}
		// Its folder may be there already, which mmd fails for.
		if parent, _, ok := strings.Cut(name, "/"); ok {
			_ = exec.CommandContext(ctx, "mmd", "-D", "s", "-i", drive, "::"+parent).Run()
		}
		if err := runTool(ctx, "mcopy", "-D", "o", "-i", drive, src, "::"+name); err != nil {
			return err
		}
	}
	return nil
}

// stickStart finds where on a stick its file system starts, from its
// partition table.
func stickStart(disk io.ReaderAt) (int64, error) {
	const sector = 512
	header := make([]byte, sector)
	if _, err := disk.ReadAt(header, sector); err != nil {
		return 0, err
	}
	if string(header[:8]) != "EFI PART" {
		return 0, errors.New("it has no GPT partition table")
	}
	table := int64(binary.LittleEndian.Uint64(header[72:])) * sector
	count, size := binary.LittleEndian.Uint32(header[80:]), binary.LittleEndian.Uint32(header[84:])
	if count > 128 || size < 128 || size > 4096 {
		return 0, errors.New("its partition table is damaged")
	}
	entry, boot := make([]byte, size), make([]byte, sector)
	for i := range int64(count) {
		if _, err := disk.ReadAt(entry, table+i*int64(size)); err != nil {
			return 0, err
		}
		start := int64(binary.LittleEndian.Uint64(entry[32:])) * sector
		if start == 0 {
			continue
		}
		if _, err := disk.ReadAt(boot, start); err != nil {
			return 0, err
		}
		if string(boot[82:87]) == "FAT32" {
			return start, nil
		}
	}
	return 0, errors.New("it has no FAT32 file system")
}

// stickLabelled says a server sees its stick, whatever its device is
// called.
const stickLabelled = "test -e /dev/disk/by-label/" + system.StickLabel

// stickKeeps is how long a server may take to write a change of its
// settings to the stick.
const stickKeeps = 2 * time.Minute
