package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
)

const (
	// poolName is the pool the harness makes.
	poolName = "e2e"
	// poolScript prints the serial number of the disk the pool is mounted
	// from, and the filesystem on it.
	poolScript = `lsblk --nodeps --noheadings --output SERIAL,FSTYPE ` +
		`"$(findmnt --noheadings --nofsroot --output SOURCE --mountpoint /mnt/racksail/` + poolName + `)"`
)

// session is a panel that an admin is signed in to.
type session struct {
	panel  string
	client *http.Client
	// username and password are the admin's, with which the session confirms
	// it's them when the panel asks, and signs in again.
	username, password string
}

// signIn signs in to the panel as its first admin, the way the person who set
// the server up does, and chooses password for them. The installer makes its
// admin the panel's as well, and one with only SSH keys has no password there
// until a sign-in link from the console's command lets them choose it. A
// converted server has no admin yet, and keeps a setup code to make one with.
func signIn(ctx context.Context, s SSH, panel, password string) (*session, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	p := &session{panel: panel, client: &http.Client{Transport: panelClient.Transport, Jar: jar, Timeout: 2 * time.Minute}, username: s.User, password: password}
	var setup struct{ Required bool }
	if err := p.call(ctx, http.MethodGet, "/auth/setup", nil, &setup); err != nil {
		return nil, fmt.Errorf("asking whether the panel has an admin: %w", err)
	}
	if setup.Required {
		code, err := s.Run(ctx, "sudo -n cat /var/lib/racksail/setup-code")
		if err != nil {
			return nil, fmt.Errorf("reading the setup code: %w: %s", err, bytes.TrimSpace(code))
		}
		admin := map[string]string{"code": strings.TrimSpace(string(code)), "username": s.User, "password": password}
		if err := p.call(ctx, http.MethodPost, "/auth/setup", admin, nil); err != nil {
			return nil, fmt.Errorf("making the panel's first admin: %w", err)
		}
		return p, nil
	}
	out, err := s.Run(ctx, "sudo -n racksail console reset-password "+s.User)
	if err != nil {
		return nil, fmt.Errorf("making a sign-in link for %s: %w: %s", s.User, err, bytes.TrimSpace(out))
	}
	_, code, found := strings.Cut(string(out), "/activate#")
	if !found {
		return nil, fmt.Errorf("there is no sign-in link in %q", out)
	}
	if err := p.call(ctx, http.MethodPost, "/auth/links/use", map[string]string{"code": strings.TrimSpace(code), "password": password}, nil); err != nil {
		return nil, fmt.Errorf("signing in with the link for %s: %w", s.User, err)
	}
	return p, nil
}

// call sends a request to the panel's API, with in as its body unless it is
// nil, and reads the answer into out unless that is nil.
func (p *session) call(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	data, err := p.send(ctx, method, path, "application/json", body)
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(data, out)
}

// send sends a request with a body of any type, and returns the answer. Some
// the panel takes only from someone who confirmed a moment ago that it's them,
// such as one that deletes data: then the session does that, and sends the
// request again. So it does when an update signed the admin out.
func (p *session) send(ctx context.Context, method, path, contentType string, body []byte) ([]byte, error) {
	data, err := p.request(ctx, method, path, contentType, body)
	var r *refusal
	if errors.As(err, &r) && r.status == http.StatusUnauthorized && p.older() {
		log.Print("  the update signed the admin out, who signs in again")
		if err := p.give(ctx, "/auth/sign-in", map[string]string{"username": p.username, "password": p.password}); err != nil {
			return nil, fmt.Errorf("signing in again: %w", err)
		}
		data, err = p.request(ctx, method, path, contentType, body)
	}
	if !errors.As(err, &r) || r.code != "auth.step_up_required" {
		return data, err
	}
	if err := p.give(ctx, "/session/step-up", map[string]string{"password": p.password}); err != nil {
		return nil, fmt.Errorf("confirming it's the admin: %w", err)
	}
	return p.request(ctx, method, path, contentType, body)
}

// give sends what the admin types to prove who they are.
func (p *session) give(ctx context.Context, path string, typed map[string]string) error {
	body, err := json.Marshal(typed)
	if err != nil {
		return err
	}
	_, err = p.request(ctx, http.MethodPost, path, "application/json", body)
	return err
}

// older reports whether the admin signed in at a release before
// 0.2.0-beta.5. Those kept the session in a cookie that other pages at the
// server's name could set as well, which panels since don't take over HTTPS,
// so everyone signs in once more after that update.
func (p *session) older() bool {
	at, err := url.Parse(p.panel)
	return err == nil && p.client.Jar != nil && slices.ContainsFunc(p.client.Jar.Cookies(at), func(c *http.Cookie) bool { return c.Name == auth.SessionCookie })
}

// request sends a request as it is, and returns the answer.
func (p *session) request(ctx context.Context, method, path, contentType string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, p.panel+"/api/v1"+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var problem struct{ Code string }
		// What isn't from the panel's API has no code.
		_ = json.Unmarshal(data, &problem)
		return nil, &refusal{status: resp.StatusCode, code: problem.Code, text: fmt.Sprintf("%s %s: %s: %s", method, path, resp.Status, bytes.TrimSpace(data))}
	}
	return data, nil
}

// refusal is an answer of the panel's that isn't a success, with the code its
// error has.
type refusal struct {
	status     int
	code, text string
}

func (r *refusal) Error() string { return r.text }

// refused reports whether the panel answered with a status.
func refused(err error, status int) bool {
	var r *refusal
	return errors.As(err, &r) && r.status == status
}

// changeSet is a change as the panel answers it.
type changeSet struct {
	ID, State, Error string
	Changes          []struct {
		Op, Kind, ID string
		// Output is what an action returned.
		Output json.RawMessage
	}
}

// made is the ID of the resource of one of the kinds that a change makes,
// empty when it makes none.
func (c changeSet) made(kinds ...string) string {
	for _, ch := range c.Changes {
		if ch.Op == "create" && slices.Contains(kinds, ch.Kind) {
			return ch.ID
		}
	}
	return ""
}

// change sends a change to the panel and waits until it is applied.
func (p *session) change(ctx context.Context, path string, in any, every time.Duration) error {
	return p.apply(ctx, http.MethodPost, path, in, every)
}

// apply does that with any method.
func (p *session) apply(ctx context.Context, method, path string, in any, every time.Duration) error {
	var set changeSet
	if err := p.call(ctx, method, path, in, &set); err != nil {
		return err
	}
	return p.applied(ctx, set, every)
}

// applied waits until a change the panel took is applied.
func (p *session) applied(ctx context.Context, set changeSet, every time.Duration) error {
	for set.State == "planned" || set.State == "applying" {
		select {
		case <-ctx.Done():
			return fmt.Errorf("the change is still %s: %w", set.State, context.Cause(ctx))
		case <-time.After(every):
		}
		if err := p.call(ctx, http.MethodGet, "/changesets/"+set.ID, nil, &set); err != nil {
			return err
		}
	}
	if set.State != "applied" {
		return fmt.Errorf("the change is %s: %s", set.State, set.Error)
	}
	return nil
}

// turnOn turns a module on, with those it needs, unless it is on already.
func (p *session) turnOn(ctx context.Context, module string, every time.Duration) error {
	var m struct{ State string }
	if err := p.call(ctx, http.MethodGet, "/modules/"+module, nil, &m); err != nil {
		return fmt.Errorf("asking whether the %s module is on: %w", module, err)
	}
	if m.State == "on" || m.State == "active" {
		return nil
	}
	if err := p.change(ctx, "/modules/"+module+"/actions/turn_on", struct{}{}, every); err != nil {
		return fmt.Errorf("turning the %s module on: %w", module, err)
	}
	return nil
}

// turnOnAll turns modules on, those that need another of them after it.
func (p *session) turnOnAll(ctx context.Context, modules []string, every time.Duration) error {
	for len(modules) > 0 {
		var later []string
		var why error
		for _, m := range modules {
			if err := p.turnOn(ctx, m, every); refused(err, http.StatusConflict) {
				later, why = append(later, m), err
			} else if err != nil {
				return err
			}
		}
		if len(later) == len(modules) {
			return why
		}
		modules = later
	}
	return nil
}

// checkPool makes a pool of a type on a disk the install left empty, the way
// a person does: as the panel's first admin, with the storage module turned
// on, on a disk picked from those the panel lists, and for ZFS, allowed in
// the module's settings first. Then it checks on the server that the pool is
// mounted from that disk. The admin's password goes in passwordFile, for
// whoever keeps the machine. All of it must finish within timeout.
func checkPool(ctx context.Context, s SSH, panel, serial, poolType, passwordFile string, timeout, every time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	log.Printf("making a %s pool on the disk %s", poolType, serial)
	password := rand.Text()
	if err := os.WriteFile(passwordFile, []byte(password+"\n"), 0o600); err != nil {
		return err
	}
	p, err := signIn(ctx, s, panel, password)
	if err != nil {
		return err
	}
	if poolType == "zfs" {
		if err := p.turnOn(ctx, "storage", every); err != nil {
			return err
		}
		if err := p.allowZFS(ctx); err != nil {
			return fmt.Errorf("allowing ZFS: %w", err)
		}
	}
	if err := p.makePool(ctx, serial, poolType, every); err != nil {
		return err
	}
	if poolType == "zfs" {
		return checkZFS(ctx, s, serial)
	}
	out, err := s.Run(ctx, poolScript)
	if err != nil {
		return fmt.Errorf("the pool isn't mounted: %w: %s", err, bytes.TrimSpace(out))
	}
	if got := strings.Join(strings.Fields(string(out)), " "); got != serial+" btrfs" {
		return fmt.Errorf("the pool is mounted from %q, not from Btrfs on the disk %s", got, serial)
	}
	log.Printf("the pool is mounted from the disk %s", serial)
	return nil
}

// makePool turns the storage module on and makes a pool of a type on a disk
// picked from those the panel lists.
func (p *session) makePool(ctx context.Context, serial, poolType string, every time.Duration) error {
	if err := p.turnOn(ctx, "storage", every); err != nil {
		return err
	}
	type disk struct {
		Serial    string
		Available bool
	}
	var inventory struct{ Disks []disk }
	if err := p.call(ctx, http.MethodGet, "/storage/inventory", nil, &inventory); err != nil {
		return fmt.Errorf("listing the disks: %w", err)
	}
	i := slices.IndexFunc(inventory.Disks, func(d disk) bool { return d.Serial == serial })
	switch {
	case i < 0:
		return fmt.Errorf("the panel doesn't list the disk %s: %+v", serial, inventory.Disks)
	case !inventory.Disks[i].Available:
		return fmt.Errorf("the disk %s isn't free for a pool; give the machine more disks than the system takes, with -disks", serial)
	}
	pool := map[string]any{
		"confirm": poolName,
		"spec":    map[string]any{"name": poolName, "type": poolType, "layout": "single", "disks": []map[string]string{{"serial": serial}}},
	}
	if err := p.change(ctx, "/storage/pools", pool, every); err != nil {
		return fmt.Errorf("making a pool on the disk %s: %w", serial, err)
	}
	return nil
}

// zfsChecks are what checkZFS runs on the server, each with what it shows
// when it fails: the pool is there and healthy, mounted with ZFS, on the
// disk; DKMS compiled the module for the kernel that runs; and apt takes
// from Debian's contrib ZFS alone, so b43-fwcutter, which contrib has too,
// isn't to be installed.
var zfsChecks = []struct{ script, what string }{
	{`test "$(sudo -n zpool list -H -o health ` + poolName + `)" = ONLINE`, "the ZFS pool isn't online"},
	{`test "$(findmnt --noheadings --output FSTYPE --mountpoint /mnt/racksail/` + poolName + `)" = zfs`, "the pool isn't mounted with ZFS"},
	{`sudo -n zpool status -P ` + poolName + ` | grep -q -- "$SERIAL"`, "the pool isn't on the disk"},
	{`sudo -n dkms status -m zfs -k "$(uname -r)" | grep -q installed`, "DKMS didn't compile ZFS for the kernel that runs"},
	{`dpkg-query -W -f '${Status}' linux-headers-"$(uname -r)" | grep -q 'install ok installed'`, "the kernel's headers aren't installed"},
	{`test -f /etc/apt/sources.list.d/racksail-zfs.sources && test -f /etc/apt/preferences.d/racksail-zfs.pref`, "contrib isn't turned on for ZFS"},
	{`apt-cache policy b43-fwcutter | grep -q 'Candidate: (none)'`, "apt would install from contrib what isn't ZFS"},
}

// checkZFS checks on the server that the ZFS pool is mounted from a disk,
// and that ZFS came as the storage module sets it up.
func checkZFS(ctx context.Context, s SSH, serial string) error {
	var errs []error
	for _, c := range zfsChecks {
		if out, err := s.Run(ctx, "SERIAL="+serial+"; "+c.script); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w: %s", c.what, err, bytes.TrimSpace(out)))
		}
	}
	if err := errors.Join(errs...); err != nil {
		out, _ := s.Run(ctx, "sudo -n zpool status -P; sudo -n dkms status; apt-cache policy zfsutils-linux b43-fwcutter; sudo -n tail -n 40 /var/log/racksail-zfs-build.log")
		return fmt.Errorf("%w\n%s", err, out)
	}
	log.Printf("the ZFS pool is mounted from the disk %s", serial)
	return nil
}
