package installer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/hooks/addons"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Console is the server's console at work: what its status screen shows and
// what its menu does. The menu opens to an admin of the server, a member
// of its sudo group, with their Linux password, and what it does is
// recorded in the panel's audit log under their name.
type Console struct {
	Backend *system.Backend
	// Client runs the console's operations in its own process; they are
	// local, so no other caller may. Runtime is its runtime, which puts
	// back a network change nobody kept in time.
	Client   agent.Client
	Runtime  *agent.Runtime
	StateDir string
	Version  string
	// Listen is the panel's listen address, from its settings.
	Listen   string
	Requests Requests
	// Cmdline is the kernel command line, which can hold the safe mode
	// boot option.
	Cmdline []byte

	mu     sync.Mutex
	failed int
	until  time.Time
	now    func() time.Time
}

func (c *Console) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// Status reads what the status screen shows, with the panel's one-time
// setup code while it has no admin.
func (c *Console) Status(ctx context.Context) (ConsoleStatus, string) {
	s := GatherStatus(ctx, c.Backend, c.Version, c.Listen)
	code, err := c.Backend.Files.ReadFile(ctx, filepath.Join(c.StateDir, "setup-code"), 256)
	if err != nil {
		return s, ""
	}
	return s, strings.TrimSpace(string(code))
}

// Ports lists the server's network ports, for the network screen.
func (c *Console) Ports(ctx context.Context) ([]system.Interface, error) {
	return c.Backend.Network.Interfaces(ctx)
}

// ErrSignIn is a sign-in to the console's menu that didn't work, without
// saying whether the login or the password was wrong.
var ErrSignIn = errors.New("that login and password don't open the menu; it takes an admin of this server, a member of its sudo group")

// SignInWaitError is a sign-in to the console's menu refused after too many
// wrong passwords, until Wait has passed.
type SignInWaitError struct{ Wait time.Duration }

func (e *SignInWaitError) Error() string {
	return fmt.Sprintf("too many wrong passwords; try again in %s", e.Wait)
}

// ErrUplinkUnchanged is a network change to what the uplink is already.
var ErrUplinkUnchanged = errors.New("the server's uplink has this configuration already")

// signInDelay is how long the menu waits after wrong passwords: three are
// free, then each doubles the wait, up to five minutes.
func signInDelay(failed int) time.Duration {
	if failed < 3 {
		return 0
	}
	d := 15 * time.Second << min(failed-3, 5)
	return min(d, 5*time.Minute)
}

// SignIn checks an admin's Linux login and password against the server's
// own /etc/shadow, as the console's login prompt would, and that they are
// in the sudo group.
func (c *Console) SignIn(ctx context.Context, login, password string) error {
	c.mu.Lock()
	if wait := c.until.Sub(c.clock()); wait > 0 {
		c.mu.Unlock()
		return &SignInWaitError{Wait: wait.Round(time.Second)}
	}
	c.mu.Unlock()
	ok, err := c.verify(ctx, login, password)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !ok {
		c.failed++
		c.until = c.clock().Add(signInDelay(c.failed))
		c.Audit(ctx, login, "console.sign_in", "A wrong password was given for the console's menu", "failed")
		return ErrSignIn
	}
	c.failed, c.until = 0, time.Time{}
	c.Audit(ctx, login, "console.sign_in", "Signed in to the console's menu", "success")
	return nil
}

func (c *Console) verify(ctx context.Context, login, password string) (bool, error) {
	if login == "" || password == "" || strings.ContainsAny(login, ":\n") {
		return false, nil
	}
	group, err := c.Backend.Files.ReadFile(ctx, "/etc/group", 1<<20)
	if err != nil {
		return false, err
	}
	if !member(group, "sudo", login) {
		return false, nil
	}
	shadow, err := c.Backend.Files.ReadFile(ctx, "/etc/shadow", 4<<20)
	if err != nil {
		return false, err
	}
	var hash string
	sc := bufio.NewScanner(bytes.NewReader(shadow))
	for sc.Scan() {
		if fields := strings.Split(sc.Text(), ":"); len(fields) > 1 && fields[0] == login {
			hash = fields[1]
		}
	}
	// A locked login, or one that signs in with keys alone, has no password
	// to give.
	if hash == "" || strings.HasPrefix(hash, "!") || strings.HasPrefix(hash, "*") {
		return false, nil
	}
	ok, _, err := auth.VerifyPassword(ctx, hash, password)
	if errors.Is(err, auth.ErrHashFormat) {
		return false, nil
	}
	return ok, err
}

// member reports whether login is in group according to /etc/group.
func member(groupFile []byte, group, login string) bool {
	sc := bufio.NewScanner(bytes.NewReader(groupFile))
	for sc.Scan() {
		fields := strings.Split(sc.Text(), ":")
		if len(fields) == 4 && fields[0] == group {
			for _, m := range strings.Split(fields[3], ",") {
				if m == login {
					return true
				}
			}
		}
	}
	return false
}

// Start brings the console's drop-in and the login message's script up to
// date with this version, as a self-update leaves them as they were, so
// the console runs the new drop-in when it next starts. It then picks up a
// network change an earlier console left waiting, which goes back as it was
// unless an admin keeps it in time, and until ctx ends records in the
// panel's audit log each change the agent put back because nobody kept it.
func (c *Console) Start(ctx context.Context) error {
	var errs []error
	if c.Client != nil {
		if _, err := agent.RefreshConsoleScreen.Call(ctx, c.Client, agent.Empty{}, agent.CallOptions{}); err != nil {
			errs = append(errs, fmt.Errorf("bringing the console's drop-in up to date: %w", err))
		}
	}
	if c.Runtime == nil {
		return errors.Join(errs...)
	}
	events, stop := c.Runtime.Subscribe()
	go func() {
		defer stop()
		for {
			select {
			case <-ctx.Done():
				return
			case e, ok := <-events:
				if !ok {
					return
				}
				if e.Type == agent.EventUplinkRolledBack && !e.Undone {
					c.Audit(ctx, e.By, "console.network.update", "The server's uplink went back as it was, as nobody kept the change in time", "success")
				}
			}
		}
	}()
	if err := c.Runtime.RecoverUplink(ctx); err != nil {
		errs = append(errs, fmt.Errorf("putting back a network change nobody kept: %w", err))
	}
	return errors.Join(errs...)
}

// ApplyUplink gives the server's uplink the network n on probation: unless
// KeepUplink is called within confirm, the agent puts the old one back, so
// the change can't outlive its time whatever becomes of the console.
func (c *Console) ApplyUplink(ctx context.Context, by string, n Network, confirm time.Duration) (agent.UplinkChange, error) {
	files, err := n.Render()
	if err != nil {
		return agent.UplinkChange{}, err
	}
	in := agent.UplinkInput{Files: map[string]string{}, ConfirmWithin: max(int(confirm/time.Second), 1), By: by, Summary: describeUplink(n)}
	for name, data := range files {
		in.Files[name] = string(data)
	}
	res, err := agent.ApplyUplink.Call(ctx, c.Client, in, agent.CallOptions{})
	if err == nil && res.Pending == nil {
		err = ErrUplinkUnchanged
	}
	outcome := "success"
	if err != nil {
		outcome = "failed"
	}
	c.Audit(ctx, by, "console.network.update", "Changed the server's uplink from the console, until kept: "+in.Summary, outcome)
	if err != nil {
		return agent.UplinkChange{}, err
	}
	return *res.Pending, nil
}

// KeepUplink keeps the network change waiting.
func (c *Console) KeepUplink(ctx context.Context, by, token string) error {
	_, err := agent.ConfirmUplink.Call(ctx, c.Client, agent.UplinkTokenInput{Token: token}, agent.CallOptions{})
	outcome := "success"
	if err != nil {
		outcome = "failed"
	}
	c.Audit(ctx, by, "console.network.update", "Kept the change to the server's uplink", outcome)
	return err
}

// RevertUplink puts the uplink back as it was before the change waiting,
// without waiting for its time to run out.
func (c *Console) RevertUplink(ctx context.Context, by, token string) error {
	_, err := agent.RollBackUplink.Call(ctx, c.Client, agent.UplinkTokenInput{Token: token}, agent.CallOptions{})
	outcome := "success"
	if err != nil {
		outcome = "failed"
	}
	c.Audit(ctx, by, "console.network.update", "Put the server's uplink back as it was before the change", outcome)
	return err
}

// PendingUplink reports the network change waiting to be kept, if any, and
// how the last one ended.
func (c *Console) PendingUplink(ctx context.Context) (agent.UplinkStatus, error) {
	return agent.GetUplinkChange.Call(ctx, c.Client, agent.Empty{}, agent.CallOptions{})
}

func describeUplink(n Network) string {
	out := "DHCP"
	if n.Mode == "static" {
		out = n.Address + " via " + n.Gateway
	}
	if n.VLAN > 0 {
		out += fmt.Sprintf(" on VLAN %d", n.VLAN)
	}
	if n.Interface != "" {
		out += " on " + n.Interface
	}
	return out
}

// ResetPanelPassword asks the panel for a sign-in link with which a panel
// user chooses a new password; the panel also lifts a lockout, and removes
// their second sign-in steps when asked.
func (c *Console) ResetPanelPassword(ctx context.Context, by, username string, removeTwoFactor bool) (ConsoleResponse, error) {
	resp, err := c.Requests.Ask(ctx, ConsoleRequest{Action: RequestReset, By: by, Username: username, RemoveTwoFactor: removeTwoFactor})
	if err != nil {
		return resp, err
	}
	// A panel that doesn't know its own name gives the link's path, which
	// works at each of its addresses.
	if strings.HasPrefix(resp.Link, "/") {
		if urls := GatherStatus(ctx, c.Backend, c.Version, c.Listen).PanelURLs; len(urls) > 0 {
			resp.Link = strings.TrimSuffix(urls[0], "/") + resp.Link
		}
	}
	return resp, nil
}

// SafeModeOn reports whether safe mode is on.
func (c *Console) SafeModeOn() bool {
	return addons.OpenSafeMode(c.StateDir, c.Cmdline).Active()
}

// SafeMode turns safe mode on, which stops every add-on within seconds.
func (c *Console) SafeMode(ctx context.Context, by string) error {
	path := addons.ConsoleFlag(c.StateDir)
	if err := addons.WriteFlag(path, "Turned on from the console's menu by "+by+".", c.clock()); err != nil {
		return err
	}
	owner := c.Requests.Owner
	if owner == nil {
		owner = panelOwner
	}
	if err := owner(path); err != nil {
		return err
	}
	c.Audit(ctx, by, "console.safe_mode.enter", "Turned safe mode on from the console", "success")
	return nil
}

// Power restarts the machine with "reboot" or shuts it down with
// "poweroff".
func (c *Console) Power(ctx context.Context, by, action string) error {
	verb := map[string]string{"reboot": "Restarted", "poweroff": "Shut down"}[action]
	c.Audit(ctx, by, "console.power."+action, verb+" the server from the console", "success")
	_, err := agent.PowerMachine.Call(ctx, c.Client, agent.PowerInput{Action: action}, agent.CallOptions{})
	return err
}

// Shell opens the admin's own login shell, from which sudo makes them root.
func (c *Console) Shell(ctx context.Context, by string) *exec.Cmd {
	c.Audit(ctx, by, "console.shell", "Opened a shell from the console", "success")
	return exec.Command("/usr/sbin/runuser", "--login", by)
}

// Audit records something done at the console in the panel's audit log.
// The panel may not be running, which is often why someone is at the
// console, so it waits a few seconds at most.
func (c *Console) Audit(ctx context.Context, by, what, summary, outcome string) {
	if c.Requests.Dir == "" {
		return
	}
	req := ConsoleRequest{Action: RequestAudit, By: by, What: what, Summary: summary, Outcome: outcome, Time: c.clock()}
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = c.Requests.Ask(ctx, req)
	}()
}
