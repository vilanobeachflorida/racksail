package vms

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// What the simulated server knows of the module's software: distrobuilder
// putting drivers into Windows media, and an installation image to
// download, for trying the ISO library in development.

// SampleISO is an installation image the simulated server downloads, with
// the list of checksums published beside it.
const (
	SampleISO          = "https://cdimage.debian.org/cdimage/archive/13.1.0/amd64/iso-cd/debian-13.1.0-amd64-netinst.iso"
	SampleISOChecksums = "https://cdimage.debian.org/cdimage/archive/13.1.0/amd64/iso-cd/SHA256SUMS"
)

func init() {
	iso := func() []byte { return sampleImage("Debian 13.1.0 netinst") }
	sim.RegisterDownloadFunc(SampleISO, iso)
	sim.RegisterDownloadFunc(SampleISOChecksums, func() []byte {
		sum := sha256.Sum256(iso())
		return []byte(hex.EncodeToString(sum[:]) + "  debian-13.1.0-amd64-netinst.iso\n")
	})
	sim.RegisterDownloadFunc(VirtioDriversURL, func() []byte { return sampleImage("virtio-win drivers") })
	sim.RegisterProgram("/usr/bin/distrobuilder", simDistrobuilder)
}

// sampleImage is a simulated ISO image: a few sectors whose volume
// descriptor names it.
func sampleImage(label string) []byte {
	img := make([]byte, 34*2048)
	copy(img[16*2048:], []byte("\x01CD001\x01\x00"+strings.ToUpper(label)))
	return img
}

// simDistrobuilder puts simulated drivers into simulated Windows media, as
// distrobuilder repack-windows does, once it is installed.
func simDistrobuilder(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	b := m.Backend()
	if pkgs, err := b.Packages.Installed(ctx, "distrobuilder"); err != nil || len(pkgs) == 0 {
		return system.Output{ExitCode: 127, Stderr: []byte(cmd.Path + ": not found\n")}, nil
	}
	if len(cmd.Args) == 0 || cmd.Args[0] != "repack-windows" {
		return system.Output{ExitCode: 1, Stderr: []byte("Error: unknown command\n")}, nil
	}
	opts := map[string]string{}
	var operands []string
	args := cmd.Args[1:]
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			operands = append(operands, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "--") && i+1 < len(args):
			opts[strings.TrimPrefix(a, "--")] = args[i+1]
			i++
		default:
			operands = append(operands, a)
		}
	}
	if len(operands) != 2 || opts["drivers"] == "" {
		return system.Output{ExitCode: 1, Stderr: []byte("Error: give the source and target ISO images, and --drivers\n")}, nil
	}
	src, err := b.Files.ReadFile(ctx, operands[0], 0)
	if err != nil {
		return system.Output{ExitCode: 1, Stderr: []byte(fmt.Sprintf("Error: %v\n", err))}, nil
	}
	drivers, err := b.Files.ReadFile(ctx, opts["drivers"], 0)
	if err != nil {
		return system.Output{ExitCode: 1, Stderr: []byte(fmt.Sprintf("Error: %v\n", err))}, nil
	}
	if !bytes.Contains(src, []byte("CD001")) {
		return system.Output{ExitCode: 1, Stderr: []byte("Error: the source isn't an ISO image\n")}, nil
	}
	s, d := sha256.Sum256(src), sha256.Sum256(drivers)
	out := append(bytes.Clone(src), []byte(fmt.Sprintf("\nvirtio drivers %x for Windows %s on %s, into %x\n", d, opts["windows-version"], opts["windows-arch"], s))...)
	if err := b.Files.WriteFile(ctx, operands[1], out, 0o644, system.Owner{}); err != nil {
		return system.Output{}, err
	}
	return system.Output{Stdout: []byte("Repacked the Windows ISO with the drivers\n")}, nil
}
