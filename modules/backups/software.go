package backups

import (
	"context"
	_ "embed"
	"fmt"
	"path"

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
	for arch := range resticRelease.Files {
		a, _ := resticArchive(arch)
		a.Dest = resticDir()
		agent.PinArchive(*a)
	}
}

// ResticKey is the key restic's releases are signed with, for who looks for
// newer ones.
func ResticKey() []byte { return resticKey }

// resticRelease is the release of restic the module installs. Its checksums
// are those in the release's signed SHA256SUMS.
var resticRelease = modules.Release{
	Version: "0.20.0",
	Files: map[string]modules.Download{
		"amd64": {URL: "https://github.com/restic/restic/releases/download/v0.20.0/restic_0.20.0_linux_amd64.bz2", SHA256: "0ccd9fa7885074a24603b051e01bf9bd8b5e45d6a1791e9d9887e9e9372107f7", Size: 12639573},
		"arm64": {URL: "https://github.com/restic/restic/releases/download/v0.20.0/restic_0.20.0_linux_arm64.bz2", SHA256: "1188daded239bccb5952a01d2ad33e77a0d3dc34f9d9fc1e7fdda618d44938ef", Size: 11274882},
	},
}

// resticDir is where the module's restic is installed, and resticBinary
// the program.
func resticDir() string    { return modules.RuntimeDir("restic", resticRelease.Version) }
func resticBinary() string { return resticDir() + "/restic" }

// resticArchive is the download of restic for an architecture, checked
// against the checksum pinned here and against restic's signed list, which
// is beside it.
func resticArchive(arch string) (*system.Archive, error) {
	f, ok := resticRelease.Files[arch]
	if !ok {
		return nil, ErrArchitecture.New("arch", arch)
	}
	dir, name := path.Split(f.URL)
	return &system.Archive{
		URL: f.URL, SHA256: f.SHA256, Size: f.Size,
		Format: system.FormatFileBzip2, File: "restic", Executable: true,
		Signature: &system.ArchiveSignature{
			Key: resticSigningKey, URL: dir + "SHA256SUMS.asc", Checksums: dir + "SHA256SUMS", Name: name,
		},
	}, nil
}

// Downloads are restic's builds, and the signed list they are checked
// against.
func Downloads() []modules.Download {
	var out []modules.Download
	for arch := range resticRelease.Files {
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
	steps, err := modules.InstallSteps(ctx, rd, m.Manifest(), "restic", modules.Install{Version: resticRelease.Version, Archive: a})
	if err != nil {
		return nil, fmt.Errorf("installing restic: %w", err)
	}
	return steps, nil
}
