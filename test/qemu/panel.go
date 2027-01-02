package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// WaitForPanel polls the panel's health endpoint until it answers 200 or the
// context ends. The panel's certificate is its own, so it isn't verified.
func WaitForPanel(ctx context.Context, url string, every time.Duration) error {
	last := "none"
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url+"/api/v1/health", nil)
		resp, err := panelClient.Do(req)
		switch {
		case err == nil:
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			last = fmt.Sprintf("%s: %s", resp.Status, body)
		case ctx.Err() == nil:
			// A request the deadline cut short says less than the one
			// before it.
			last = err.Error()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the panel didn't become healthy (last answer: %s): %w", last, context.Cause(ctx))
		case <-time.After(every):
		}
	}
}

// panelStatus is what racksail status says of a server's panel.
type panelStatus struct {
	Health struct {
		Status string
		Checks []struct{ Name, Status, Message string }
	}
	Version struct{ Version string }
}

// PanelStatus asks the panel which version it runs and how each of its
// checks is, as root on the server: it tells strangers neither.
func (s SSH) PanelStatus(ctx context.Context) (panelStatus, error) {
	var st panelStatus
	// The command fails while one of the checks does, and says so all the
	// same. What sudo may have to say comes before that.
	out, err := s.Run(ctx, "sudo -n racksail status --output json")
	if i := bytes.IndexByte(out, '{'); i >= 0 && json.NewDecoder(bytes.NewReader(out[i:])).Decode(&st) == nil && st.Version.Version != "" {
		return st, nil
	}
	if err == nil {
		err = errors.New("it doesn't say which version it runs")
	}
	return st, fmt.Errorf("asking the panel for its status: %w: %s", err, bytes.TrimSpace(out))
}

// setUpCheck is the health check that passes once a new server has set
// itself up. The network module, which every server has on, installs
// nftables and loads the firewall when it first starts, and its checks
// count only once it is on.
const setUpCheck = "network.firewall"

// WaitForSetUp asks the panel for its status until all is well with
// setUpCheck among its checks, or the context ends. The panel answers
// before then: on an emulated machine, the network module can start minutes
// later and take minutes more installing nftables, all of it the agent's
// work, which leaves the server anything but idle.
func WaitForSetUp(ctx context.Context, s SSH, every time.Duration) error {
	return waitForStatus(ctx, s, every, "the server didn't finish setting itself up", func(st panelStatus) (bool, string) {
		set := st.Health.Status == "ok" && slices.ContainsFunc(st.Health.Checks, func(c struct{ Name, Status, Message string }) bool {
			return c.Name == setUpCheck && c.Status == "ok"
		})
		return set, fmt.Sprintf("%+v", st.Health)
	})
}

// waitForStatus asks the panel for its status until ready accepts it, or the
// context ends, which fails as failed with what ready says of the last one.
func waitForStatus(ctx context.Context, s SSH, every time.Duration, failed string, ready func(panelStatus) (bool, string)) error {
	last := "none"
	for {
		st, err := s.PanelStatus(ctx)
		switch {
		case err == nil:
			ok, said := ready(st)
			if ok {
				return nil
			}
			last = said
		case ctx.Err() == nil:
			// A command the deadline cut short says less than the one
			// before it.
			last = err.Error()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s (last answer: %s): %w", failed, last, context.Cause(ctx))
		case <-time.After(every):
		}
	}
}

// SSH runs commands on the server as the admin the answers file created.
type SSH struct {
	Key  string
	Port int
	User string
}

func (s SSH) command(ctx context.Context, remote string) *exec.Cmd {
	return exec.CommandContext(ctx, "ssh",
		"-i", s.Key, "-p", strconv.Itoa(s.Port),
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR",
		"-o", "BatchMode=yes", "-o", "ConnectTimeout=10",
		s.User+"@127.0.0.1", remote)
}

// Run runs a command and returns its output.
func (s SSH) Run(ctx context.Context, remote string) ([]byte, error) {
	var out bytes.Buffer
	cmd := s.command(ctx, remote)
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.Bytes(), err
}

// CopyIn copies what is in a folder here to one on the server, as root.
func (s SSH) CopyIn(ctx context.Context, dir, to string) error {
	pack := exec.CommandContext(ctx, "tar", "-C", dir, "-cf", "-", ".")
	files, err := pack.StdoutPipe()
	if err != nil {
		return err
	}
	var out bytes.Buffer
	unpack := s.command(ctx, "sudo mkdir -p "+to+" && sudo tar -C "+to+" --no-same-owner -xf -")
	unpack.Stdin, unpack.Stdout, unpack.Stderr = files, &out, &out
	if err := pack.Start(); err != nil {
		return err
	}
	if err := errors.Join(unpack.Run(), pack.Wait()); err != nil {
		return fmt.Errorf("copying %s to the server: %w: %s", dir, err, bytes.TrimSpace(out.Bytes()))
	}
	return nil
}

// Script runs a shell script as root, with the arguments given, and returns
// its output.
func (s SSH) Script(ctx context.Context, script string, args ...string) ([]byte, error) {
	var out bytes.Buffer
	cmd := s.command(ctx, "sudo sh -s -- "+strings.Join(args, " "))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(script), &out, &out
	err := cmd.Run()
	return out.Bytes(), err
}

// Wait retries until the server accepts the key.
func (s SSH) Wait(ctx context.Context, every time.Duration) error {
	var last []byte
	for {
		out, err := s.Run(ctx, "true")
		if err == nil {
			return nil
		}
		last = out
		select {
		case <-ctx.Done():
			return fmt.Errorf("SSH didn't accept the harness's key (%s): %w", strings.TrimSpace(string(last)), context.Cause(ctx))
		case <-time.After(every):
		}
	}
}

// secureBootVariable holds 1 when the firmware booted with Secure Boot on.
const secureBootVariable = "/sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c"

// SecureBootOn asks the server whether it booted with Secure Boot on. The
// variable's last byte is the state, after four bytes of attributes.
func (s SSH) SecureBootOn(ctx context.Context) (bool, error) {
	out, err := s.Run(ctx, "od -An -tu1 "+secureBootVariable)
	if err != nil {
		return false, fmt.Errorf("reading the Secure Boot state: %w: %s", err, out)
	}
	fields := strings.Fields(string(out))
	return len(fields) > 0 && fields[len(fields)-1] == "1", nil
}

// diagnostics are collected from the server after the suites, whatever
// happened. The whole journal needs root or the systemd-journal group, which
// the account the harness signs in as may not have, so it's read with sudo
// when that works without a password. The hosting accounts' services log to
// journals of their own, which are read along with the server's.
var diagnostics = map[string]string{
	"journal.txt":      "sudo -n journalctl -b --namespace='*' --no-pager -o short-iso 2>/dev/null || journalctl -b --no-pager -o short-iso",
	"units.txt":        "systemctl list-units --all --no-pager 'racksail*'",
	"failed-units.txt": "systemctl --failed --no-pager",
	"version.txt":      "/usr/local/bin/racksail version || /usr/bin/racksail version",
	"package.txt":      "dpkg-query --show --showformat='${Package} ${Version} ${Status}\\n' racksail 2>&1 || true",
	"apt-history.txt":  "cat /var/log/apt/history.log 2>&1 || true",
	"disks.txt":        "lsblk -o NAME,SIZE,TYPE,FSTYPE,LABEL,MOUNTPOINTS && findmnt --real",
	"network.txt":      "ip -br address && ip route",
	"os-release.txt":   "cat /etc/os-release",
	// Docker Engine's containers, one a line.
	"containers.json": "sudo -n sh -s -- /run/docker.sock <<'SCRIPT'\n" + containersScript + "SCRIPT",
	"container-logs.txt": `sudo -n sh -c 'for dir in /var/lib/docker/containers/*/; do
	[ -e "$dir/config.v2.json" ] || continue
	echo "== $(grep -o "\"Name\":\"/[^\"]*\"" "$dir/config.v2.json")"
	tail -n 300 "$dir"/*-json.log
done'`,
}

// CollectLogs saves the server's diagnostics into dir. It keeps going when
// a command fails, so one missing tool doesn't hide the rest.
func (s SSH) CollectLogs(ctx context.Context, dir string) error {
	var errs []error
	for name, remote := range diagnostics {
		out, err := s.Run(ctx, remote)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
		if werr := os.WriteFile(filepath.Join(dir, name), out, 0o644); werr != nil {
			errs = append(errs, werr)
		}
	}
	return errors.Join(errs...)
}

// RunSuites runs the API and browser suites against the panel, writing
// their output into the logs directory. They wait for the panel patience
// times as long as usual.
func RunSuites(ctx context.Context, repo, panel, logs string, suites []string, patience int) error {
	// Playwright reads relative paths from its configuration's directory,
	// which would put its report outside the logs.
	logs, err := filepath.Abs(logs)
	if err != nil {
		return err
	}
	env := append(os.Environ(),
		"RACKSAIL_E2E_URL="+panel,
		"RACKSAIL_E2E_INSECURE=1",
		"RACKSAIL_E2E_PATIENCE="+strconv.Itoa(patience),
		"RACKSAIL_E2E_REPORT="+filepath.Join(logs, "playwright-report"),
		"RACKSAIL_E2E_RESULTS="+filepath.Join(logs, "playwright-results"),
		"CI=1",
	)
	var errs []error
	for _, suite := range suites {
		var cmd *exec.Cmd
		switch suite {
		case "api":
			cmd = exec.CommandContext(ctx, "go", "test", "-count=1", "-v", "./test/e2e/api")
			cmd.Dir = repo
		case "ui":
			cmd = exec.CommandContext(ctx, "npx", "playwright", "test")
			cmd.Dir = filepath.Join(repo, "test", "e2e")
		default:
			return fmt.Errorf("unknown suite %q; the suites are api and ui", suite)
		}
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if werr := os.WriteFile(filepath.Join(logs, suite+".txt"), out, 0o644); werr != nil {
			errs = append(errs, werr)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("the %s suite failed (see %s.txt): %w", suite, suite, err))
		}
	}
	return errors.Join(errs...)
}

// tail returns the last lines of a log, for error messages.
func tail(file string, lines int) string {
	data, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	all := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n")
}
