package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"slices"
	"strings"
	"time"
)

// guestAddress is the address a server has in QEMU's network: the first its
// DHCP server hands out, and the one the answers with a static address name.
const guestAddress = "10.0.2.15"

// device is a phone or a computer that was told to trust the server's own
// certificate authority, and nothing else.
type device struct {
	panel  string
	trusts *x509.CertPool
}

// trustingDevice has a device trust the file the panel offers for that,
// which it gives to anyone, signed in or not.
func trustingDevice(ctx context.Context, panel string) (*device, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, panel+"/api/v1/edge/authority/file", nil)
	if err != nil {
		return nil, err
	}
	resp, err := panelClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("downloading the server's certificate authority: %w", err)
	}
	defer resp.Body.Close()
	file, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err == nil && resp.StatusCode != http.StatusOK {
		err = errors.New(resp.Status)
	}
	if err != nil {
		return nil, fmt.Errorf("downloading the server's certificate authority: %w: %s", err, file)
	}
	d := &device{panel: panel, trusts: x509.NewCertPool()}
	if !d.trusts.AppendCertsFromPEM(file) {
		return nil, fmt.Errorf("the file with the server's certificate authority has no certificate: %s", file)
	}
	return d, nil
}

// opens opens the panel by one of the server's names or addresses, which
// takes a certificate for it from an authority the device trusts.
func (d *device) opens(ctx context.Context, name string) error {
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: d.trusts, ServerName: name}, DisableKeepAlives: true,
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.panel+"/api/v1/health", nil)
	if err != nil {
		return err
	}
	req.Host = net.JoinHostPort(name, "8443")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	return nil
}

// opensAll opens the panel by every name and address of the server's, among
// which has to be the one it has in its network.
func (d *device) opensAll(ctx context.Context, p *session) error {
	var authority struct{ Names, Uncovered []string }
	if err := p.call(ctx, http.MethodGet, "/edge/authority", nil, &authority); err != nil {
		return err
	}
	if !slices.Contains(authority.Names, guestAddress) || len(authority.Uncovered) > 0 {
		return fmt.Errorf("the server's certificate authority vouches for %s, not for all of the server's names and addresses, one of which is %s: it leaves out %q",
			strings.Join(authority.Names, ", "), guestAddress, authority.Uncovered)
	}
	for _, name := range authority.Names {
		if err := d.opens(ctx, name); err != nil {
			return fmt.Errorf("a device that trusts the server's certificate authority can't open the panel at %s: %w", name, err)
		}
	}
	return nil
}

// signedIn checks that the panel still knows who this is.
func (p *session) signedIn(ctx context.Context) error {
	var now struct{ User struct{ Username string } }
	if err := p.call(ctx, http.MethodGet, "/session", nil, &now); err != nil {
		return err
	}
	if now.User.Username == "" {
		return errors.New("the panel's session has no user")
	}
	return nil
}

// stopServer has the panel restart the server or turn it off.
func (p *session) stopServer(ctx context.Context, action string, every time.Duration) error {
	var servers struct{ Items []struct{ ID string } }
	if err := p.call(ctx, http.MethodGet, "/core/server", nil, &servers); err != nil {
		return err
	}
	if len(servers.Items) != 1 {
		return fmt.Errorf("the panel has %d servers, not the one it is on", len(servers.Items))
	}
	return p.stops(ctx, "/core/server/"+servers.Items[0].ID+"/actions/"+action, nil, every)
}

// notNow are the codes with which the panel refuses to stop the server for
// a while: its packages change, as they may after a start, or a release or a
// system image it just got has yet to prove itself.
var notNow = []string{"agent.packages_changing", "agent.image_proving", "updates.proving", "updates.going_back"}

// stops sends the panel a change that restarts the server or turns it off,
// as soon as the panel does that.
func (p *session) stops(ctx context.Context, path string, in any, every time.Duration) error {
	var set changeSet
	for {
		err := p.call(ctx, http.MethodPost, path, in, &set)
		if err == nil {
			break
		}
		if r := (*refusal)(nil); !errors.As(err, &r) || !slices.Contains(notNow, r.code) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", err, context.Cause(ctx))
		case <-time.After(every):
		}
	}
	// The server can be gone before the panel is asked whether that is done.
	err := p.applied(ctx, set, every)
	if gone := (*neturl.Error)(nil); errors.As(err, &gone) {
		return nil
	}
	return err
}

// bootID changes with every start of the server.
func (s SSH) bootID(ctx context.Context) (string, error) {
	out, err := s.Run(ctx, "cat /proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", fmt.Errorf("asking which start of the server this is: %w: %s", err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// startsAgain waits until the server has started anew.
func (s SSH) startsAgain(ctx context.Context, before string) error {
	return until(ctx, "the server doesn't restart", func() (bool, error) {
		now, err := s.bootID(ctx)
		return err == nil && now != "" && now != before, err
	})
}

// checkPower opens the panel from a device that trusts the server's own
// certificate authority, restarts the server from the panel, opens the panel
// again from the same device, and turns the server off from the panel, which
// closes off. The admin's password goes in passwordFile, the panel is asked
// every so often, and all of it must finish within timeout.
func checkPower(ctx context.Context, s SSH, panel, passwordFile string, off <-chan struct{}, timeout, every time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	password := rand.Text()
	if err := os.WriteFile(passwordFile, []byte(password+"\n"), 0o600); err != nil {
		return err
	}
	p, err := signIn(ctx, s, panel, password)
	if err != nil {
		return err
	}
	d, err := trustingDevice(ctx, panel)
	if err != nil {
		return err
	}
	if err := d.opensAll(ctx, p); err != nil {
		return err
	}
	log.Print("a device that trusts the server's certificate authority opens the panel by all of the server's names")
	before, err := s.bootID(ctx)
	if err != nil {
		return err
	}
	log.Print("restarting the server from the panel")
	if err := p.stopServer(ctx, "restart", every); err != nil {
		return fmt.Errorf("restarting the server from the panel: %w", err)
	}
	if err := s.startsAgain(ctx, before); err != nil {
		return err
	}
	if err := WaitForPanel(ctx, panel, every); err != nil {
		return fmt.Errorf("after the restart: %w", err)
	}
	if err := p.signedIn(ctx); err != nil {
		return fmt.Errorf("after the restart, whoever was signed in isn't any more: %w", err)
	}
	if err := d.opensAll(ctx, p); err != nil {
		return fmt.Errorf("after the restart: %w", err)
	}
	log.Print("the server is back, and that device opens its panel; turning the server off from the panel")
	if err := p.stopServer(ctx, "shut_down", every); err != nil {
		return fmt.Errorf("turning the server off from the panel: %w", err)
	}
	select {
	case <-off:
	case <-ctx.Done():
		// What waits for the server ends with it, too.
		select {
		case <-off:
		default:
			return fmt.Errorf("the server doesn't turn off: %w", context.Cause(ctx))
		}
	}
	log.Print("the server is off")
	return nil
}
