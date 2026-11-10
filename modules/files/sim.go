package files

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The simulated server's SSH server checks its settings as sshd -t does,
// as far as the drop-ins Racksail writes go: every line a keyword sshd
// knows, with a value, under the Match block it opens with.

func init() {
	sim.RegisterProgram(progSSHD, simSSHD)
}

// matchKeywords are the keywords sshd takes in a Match block that the
// module writes.
var matchKeywords = map[string]bool{
	"AuthorizedKeysFile": true, "AuthorizedKeysCommand": true, "AuthorizedPrincipalsFile": true, "PubkeyAuthentication": true,
	"PasswordAuthentication": true, "KbdInteractiveAuthentication": true, "HostbasedAuthentication": true, "AuthenticationMethods": true,
	"ChrootDirectory": true, "ForceCommand": true, "PermitTTY": true, "DisableForwarding": true, "PermitTunnel": true, "PermitUserRC": true,
	"MaxSessions": true, "MaxAuthTries": true, "ClientAliveInterval": true, "ClientAliveCountMax": true, "UnusedConnectionTimeout": true,
	"LogLevel": true,
}

// checkLoginFile checks a drop-in of a login's settings as sshd would.
func checkLoginFile(name string, data []byte) error {
	sc := bufio.NewScanner(bytes.NewReader(data))
	matched := false
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, _ := strings.Cut(line, " ")
		value = strings.TrimSpace(value)
		switch {
		case key == "Match":
			if matched {
				return fmt.Errorf("%s line %d: a second Match block", name, n)
			}
			who, login, ok := strings.Cut(value, " ")
			if !ok || who != "User" || strings.ContainsAny(login, " \t") || login == "" {
				return fmt.Errorf("%s line %d: Match needs User and one login", name, n)
			}
			matched = true
		case !matched:
			return fmt.Errorf("%s line %d: %s outside a Match block would apply to everyone", name, n, key)
		case !matchKeywords[key]:
			return fmt.Errorf("%s line %d: Bad configuration option: %s", name, n, key)
		case value == "":
			return fmt.Errorf("%s line %d: %s needs a value", name, n, key)
		}
	}
	return sc.Err()
}

// simSSHD answers sshd -t on the simulated server.
func simSSHD(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) != 1 || cmd.Args[0] != "-t" {
		return system.Output{ExitCode: 1, Stderr: []byte("sshd: the simulated server only checks settings\n")}, nil
	}
	files := m.Backend().Files
	entries, err := files.ReadDir(ctx, system.SSHConfigDir)
	if err != nil {
		return system.Output{}, nil
	}
	for _, e := range entries {
		name := path.Base(e.Path)
		if !strings.HasPrefix(name, "racksail-") || !strings.HasSuffix(name, ".conf") {
			continue
		}
		data, err := files.ReadFile(ctx, e.Path, 1<<20)
		if err != nil {
			return system.Output{}, err
		}
		if err := checkLoginFile(e.Path, data); err != nil {
			return system.Output{ExitCode: 255, Stderr: []byte(err.Error() + "\n")}, nil
		}
	}
	return system.Output{}, nil
}
