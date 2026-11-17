package security

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The simulated server's ClamAV knows two kinds of malware: the EICAR test
// file, which every antivirus detects, and the web shells Racksail's
// rules are sure of, which ClamAV's own signatures also catch. clamscan
// reports its version with signatures published two hours ago.
func init() {
	sim.RegisterPackage("clamav-base", sim.PackageInfo{
		Version: "1.4.3+dfsg-1", DownloadBytes: 200 << 10, InstalledBytes: 600 << 10,
		Users: []sim.PackageUser{{Name: "clamav"}}, Dirs: []string{clamavConfDir, "/var/log/clamav"}, State: []string{clamavDBDir},
	})
	sim.RegisterProgram(clamdscan, simClamdscan)
	sim.RegisterProgram(clamscan, simClamscan)
}

// eicar is the EICAR test file's signature string.
const eicar = `X5O!P%@AP[4\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*`

func simClamscan(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) == 1 && cmd.Args[0] == "--version" {
		at := time.Now().UTC().Add(-2 * time.Hour)
		return system.Output{Stdout: []byte("ClamAV 1.4.3/27460/" + at.Format("Mon Jan _2 15:04:05 2006") + "\n")}, nil
	}
	return system.Output{}, &system.ExitError{Program: clamscan, ExitCode: 2, Stderr: "only --version is simulated"}
}

func simClamdscan(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	files := m.Backend().Files
	var out bytes.Buffer
	found := false
	var visit func(p string) error
	visit = func(p string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := files.Stat(ctx, p)
		if err != nil {
			fmt.Fprintf(&out, "%s: %v ERROR\n", p, err)
			return nil
		}
		switch {
		case info.Mode.IsDir():
			entries, err := files.ReadDir(ctx, p)
			if err != nil {
				fmt.Fprintf(&out, "%s: %v ERROR\n", p, err)
				return nil
			}
			for _, e := range entries {
				if err := visit(e.Path); err != nil {
					return err
				}
			}
		case info.Mode.IsRegular() && info.Size <= 100<<20:
			content, err := files.ReadFile(ctx, p, 100<<20)
			if err != nil {
				fmt.Fprintf(&out, "%s: %v ERROR\n", p, err)
				return nil
			}
			if sig := simSignature(p, content); sig != "" {
				found = true
				fmt.Fprintf(&out, "%s: %s FOUND\n", p, sig)
			}
		}
		return nil
	}
	for _, a := range cmd.Args {
		if strings.HasPrefix(a, "--") {
			continue
		}
		if err := visit(a); err != nil {
			return system.Output{}, err
		}
	}
	if found {
		return system.Output{Stdout: out.Bytes()}, &system.ExitError{Program: clamdscan, ExitCode: 1}
	}
	return system.Output{Stdout: out.Bytes()}, nil
}

// simSignature names the simulated signature a file matches.
func simSignature(name string, content []byte) string {
	if bytes.Contains(content, []byte(eicar)) {
		return "Eicar-Test-Signature"
	}
	for _, m := range ScanContent(name, content) {
		if m.Severity == SeverityCritical {
			return "Php.Webshell." + strings.TrimPrefix(m.Rule, "php.shell.")
		}
	}
	return ""
}
