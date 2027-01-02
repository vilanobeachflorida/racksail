package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/config"
)

func TestVisitorsFromTheInternet(t *testing.T) {
	now := time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)
	own := []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("2a01:4f8:1:2::/64")}
	looks := 0
	v := newVisitors()
	v.now = func() time.Time { return now }
	v.networks = func() []netip.Prefix { looks++; return own }
	expect := func(when string, since time.Time, open bool) {
		t.Helper()
		if at, got := v.since(); got != open || open && !at.Equal(since) {
			t.Errorf("%s = since %v, %v", when, at, got)
		}
	}
	expect("before anyone came", time.Time{}, false)
	// The server itself, devices at home, whatever their address, and what
	// has no address say nothing about the internet.
	for _, ip := range []string{"127.0.0.1", "::1", "192.168.1.20", "10.0.0.4", "100.64.0.9", "fd00::5", "fe80::1%eth0", "2a01:4f8:1:2::77", "::ffff:192.168.1.20", "not an address", ""} {
		v.came(ip)
		expect("after "+ip, time.Time{}, false)
	}
	if looks != 1 {
		t.Errorf("looked %d times for the server's networks", looks)
	}

	first := now
	v.came("93.184.216.34")
	expect("after someone from the internet", first, true)
	now = now.Add(5 * 24 * time.Hour)
	v.came("2606:2800:220:1::1")
	now = now.Add(5 * 24 * time.Hour)
	expect("while people keep coming", first, true)
	now = now.Add(3 * 24 * time.Hour)
	expect("a week after the last", time.Time{}, false)
	v.came("::ffff:93.184.216.34")
	expect("once someone comes again", now, true)

	// A network the server joins later is its own from then on.
	v = newVisitors()
	v.now = func() time.Time { return now }
	v.networks = func() []netip.Prefix { return own }
	v.came("192.168.1.20")
	now = now.Add(networksFor)
	own = append(own, netip.MustParsePrefix("2a02:8100:5:6::/64"))
	v.came("2a02:8100:5:6::9")
	expect("after a device in a new network", time.Time{}, false)
}

func TestStrangers(t *testing.T) {
	v := newVisitors()
	v.networks = func() []netip.Prefix {
		return []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("2a01:4f8:1:2::/64")}
	}
	for ip, want := range map[string]bool{
		"93.184.216.34": true, "::ffff:93.184.216.34": true, "2606:2800:220:1::1": true, "2a01:4f8:1:3::77": true,
		"2a01:4f8:1:2::77": false, "192.168.1.20": false, "10.0.0.4": false, "127.0.0.1": false, "100.64.0.9": false, "fe80::1%eth0": false,
	} {
		if v.stranger(netip.MustParseAddr(ip)) != want {
			t.Errorf("%s is a stranger: %v", ip, !want)
		}
	}
	if v.stranger(netip.Addr{}) {
		t.Error("no address is a stranger")
	}
	if _, open := v.since(); open {
		t.Error("asking about someone counts as a visit")
	}
}

func TestOwnNetworks(t *testing.T) {
	networks := ownNetworks()
	for _, ip := range []string{"127.0.0.1"} {
		found := false
		for _, n := range networks {
			found = found || n.Contains(netip.MustParseAddr(ip))
		}
		if !found {
			t.Errorf("%s is in none of %v", ip, networks)
		}
	}
	for _, n := range networks {
		if !n.IsValid() || n != n.Masked() {
			t.Errorf("network %v", n)
		}
	}
}

// Other devices at home are the server's own, whatever their addresses, and a
// provider's other customers aren't.
func TestNeighborsAtAProviderAreStrangers(t *testing.T) {
	for _, tt := range []struct {
		where string
		addrs []string
		own   []string
		not   []string
	}{
		{"at home", []string{"192.168.1.5/24", "2a01:4f8:1:2::5/64", "fd00::5/64", "fe80::5/64"},
			[]string{"2a01:4f8:1:2::5", "2a01:4f8:1:2::77"}, []string{"93.184.216.34", "2a01:4f8:1:3::77"}},
		{"at a provider", []string{"93.184.216.5/24", "2a01:4f8:1:2::5/64", "10.0.0.5/16", "fe80::5/64"},
			[]string{"93.184.216.5", "2a01:4f8:1:2::5", "10.0.0.77"}, []string{"93.184.216.77", "2a01:4f8:1:2::77"}},
	} {
		v := newVisitors()
		v.networks = func() []netip.Prefix {
			var at []netip.Prefix
			for _, a := range tt.addrs {
				at = append(at, netip.MustParsePrefix(a))
			}
			return networksOf(at)
		}
		for _, ip := range append(slices.Clone(tt.own), tt.not...) {
			if got, want := v.stranger(netip.MustParseAddr(ip)), slices.Contains(tt.not, ip); got != want {
				t.Errorf("%s, %s is a stranger: %v", tt.where, ip, got)
			}
		}
	}
}

// An admin whose password is all that protects their sign-in reads so on the
// home screen from when someone came from the internet on, and no sooner.
func TestAPanelOnTheInternetAsksForASecondStep(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	cfg, err := config.Dev(dir, config.DevAddresses{Panel: "127.0.0.1:0", EdgeHTTP: "127.0.0.1:0", EdgeHTTPS: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := newDevServer(ctx, cfg, dir, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close(context.Background())
	const password = "marmalade lantern sextant"
	hash, err := auth.HashPassword(ctx, password)
	if err != nil {
		t.Fatal(err)
	}
	answers := filepath.Join(dir, "installer-admin.json")
	raw, _ := json.Marshal(identity.InstallerAccount{Username: "ada", PasswordHash: hash})
	if err := os.WriteFile(answers, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.core.identity.Bootstrap(ctx, answers); err != nil {
		t.Fatal(err)
	}
	apiServer, err := d.core.apiServer(d.core.identity, true)
	if err != nil {
		t.Fatal(err)
	}
	defer apiServer.Close()
	srv := httptest.NewServer(apiServer.Handler())
	defer srv.Close()

	var session string
	send := func(from, method, path, body string) (status int, answer string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Forwarded-For", from)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if session != "" {
			req.Header.Set("Cookie", session)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		for _, c := range resp.Cookies() {
			if c.Name == auth.SessionCookie && c.Value != "" {
				session = c.Name + "=" + c.Value
			}
		}
		read, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(read)
	}
	ask := func(from, method, path, body string) string {
		t.Helper()
		status, answer := send(from, method, path, body)
		if status != http.StatusOK {
			t.Fatalf("%s %s = %d %s", method, path, status, answer)
		}
		return answer
	}
	const notice = `"code":"sign_in_password_alone"`
	ask("192.168.1.20", "POST", "/api/v1/auth/sign-in", `{"username":"ada","password":"`+password+`"}`)
	if got := ask("192.168.1.20", "GET", "/api/v1/inbox", ""); strings.Contains(got, notice) {
		t.Errorf("before anyone came from the internet = %s", got)
	}
	mine := session
	session = ""
	// They don't get the file that has devices trust the server, nor does
	// the sign-in page offer it to them, as it does at home.
	for from, outside := range map[string]bool{"93.184.216.34": true, "192.168.1.20": false} {
		if got := ask(from, "GET", "/api/v1/auth/options", ""); !strings.Contains(got, fmt.Sprintf(`"outside":%v`, outside)) {
			t.Errorf("how to sign in from %s = %s", from, got)
		}
		if status, got := send(from, "GET", "/api/v1/edge/authority/file", ""); (status == http.StatusUnauthorized) != outside {
			t.Errorf("the authority's file from %s = %d %s", from, status, got)
		}
	}
	session = mine
	if got := ask("192.168.1.20", "GET", "/api/v1/inbox", ""); !strings.Contains(got, notice) {
		t.Errorf("after someone did = %s", got)
	}
}
