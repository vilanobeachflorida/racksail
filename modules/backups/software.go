package backups

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// resticKey is the key restic's maintainer, Alexander Neumann, signs the
// checksums of every release with (fingerprint CF8F 18F2 8445 7597 3F79
// D4E1 91A6 868B D3F7 A907), with its self-signatures alone.
//
//go:embed keys/restic.asc
var resticKey []byte

// resticSigningKey names the key archives are checked against.
const resticSigningKey = "restic"

func init() {
	agent.RegisterSigningKey(resticSigningKey, resticKey)
	// Root runs restic for every backup, so nothing but the release pinned
	// here is unpacked where it runs from.
	agent.Guard(modules.RuntimeDir("restic", ""))
	for arch := range resticBuilds {
		a, _ := resticArchive(arch)
		a.Dest = resticDir()
		agent.PinArchive(*a)
	}
}

// ResticVersion is the release of restic the module installs.
const ResticVersion = "0.19.1"

// resticBuild is one of restic's builds: its size and its SHA-256, as the
// release's signed SHA256SUMS lists it.
type resticBuild struct {
	Size   int64
	SHA256 string
}

// resticBuilds are restic 0.19.1's builds by architecture.
var resticBuilds = map[string]resticBuild{
	"amd64": {Size: 10107515, SHA256: "f415415624dcc452f2a02b8c33641791a8c6d6d3b65bbb3543fcf9a25151585c"},
	"arm64": {Size: 9044264, SHA256: "a5f64aaab53d51e311fa3829124c5b703f2d14cf187d8640b6be3b2b49376465"},
}

// resticRelease is where restic's releases are published.
const resticRelease = "https://github.com/restic/restic/releases/download/v" + ResticVersion + "/"

// resticDir is where the module's restic is installed, and resticBinary
// the program.
func resticDir() string    { return modules.RuntimeDir("restic", ResticVersion) }
func resticBinary() string { return resticDir() + "/restic" }

// resticArchive is the download of restic for an architecture, checked
// against the checksum pinned here and against restic's signed list.
func resticArchive(arch string) (*system.Archive, error) {
	build, ok := resticBuilds[arch]
	if !ok {
		return nil, ErrArchitecture.New("arch", arch)
	}
	name := "restic_" + ResticVersion + "_linux_" + arch + ".bz2"
	return &system.Archive{
		URL: resticRelease + name, SHA256: build.SHA256, Size: build.Size,
		Format: system.FormatFileBzip2, File: "restic", Executable: true,
		Signature: &system.ArchiveSignature{
			Key: resticSigningKey, URL: resticRelease + "SHA256SUMS.asc", Checksums: resticRelease + "SHA256SUMS", Name: name,
		},
	}, nil
}

// Downloads are restic's builds, and the signed list they are checked
// against.
func Downloads() []modules.Download {
	var out []modules.Download
	for arch := range resticBuilds {
		a, _ := resticArchive(arch)
		out = append(out, modules.ArchiveDownloads(*a)...)
	}
	return out
}

// installSteps install restic the first time something needs it, as the
// manifest says; they do nothing once it is there.
func (m *Module) installSteps(ctx context.Context, rd store.Reader, facts system.MachineFacts) ([]agent.Step, error) {
	arch := facts.Arch
	if arch == "" {
		arch = "amd64"
	}
	a, err := resticArchive(arch)
	if err != nil {
		return nil, err
	}
	steps, err := modules.InstallSteps(ctx, rd, m.Manifest(), "restic", modules.Install{Version: ResticVersion, Archive: a})
	if err != nil {
		return nil, fmt.Errorf("installing restic: %w", err)
	}
	return steps, nil
}
