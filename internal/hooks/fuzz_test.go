package hooks

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode"
)

const fuzzManifest = `
format: 1
id: site-guard
name: Site guard
version: 0.3.0
license: Apache-2.0
source: https://example.com/site-guard
author: Example
description: Refuses sites on evil domains.
apiVersions: [v1]
hooks:
  - {point: web.site.create.validate, kind: validate, security: true, deadline: 2s}
  - {point: web.site.*.plan, kind: modify}
provides: [notifier]
permissions:
  hooks: [validate, modify]
  read: [{kind: web.site, fields: [domains]}]
  write: [{kind: web.site, fields: [cdn]}]
  network: [api.example.com]
`

// Add-on manifests come with packages from catalogs. Whatever one holds,
// reading it never panics, and what reads holds its hooks to the
// permissions it asks for and to deadlines the runner takes.
func FuzzParseAddonManifest(f *testing.F) {
	f.Add([]byte(fuzzManifest))
	f.Add([]byte("format: 1\nid: x\nhooks: [{point: core.boot, kind: system}]\n"))
	f.Add([]byte("id: [\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := ParseAddonManifest(data)
		if err != nil {
			return
		}
		for _, h := range m.Hooks {
			if !slices.Contains(m.Permissions.Hooks, h.Kind) {
				t.Fatalf("%s hook on %s without the permission", h.Kind, h.Point)
			}
			if d, err := h.DeadlineDuration(); err != nil || d <= 0 || d > MaxDeadline {
				t.Fatalf("deadline %q = %v, %v", h.Deadline, d, err)
			}
		}
		// An account's add-on only ever takes part in changes.
		if m.AccountInstalled() == nil {
			for _, h := range m.Hooks {
				if !AccountPoint(Point(h.Point)) {
					t.Fatalf("an account may install an add-on at %s", h.Point)
				}
			}
			if len(m.Provides) > 0 || m.Permissions.Override || slices.Contains(m.Permissions.Hooks, System) {
				t.Fatalf("an account may install %+v", m)
			}
		}
	})
}

// Patterns of points come from add-ons' manifests and rules.
func FuzzMatchPoint(f *testing.F) {
	f.Add("web.site.*.validate", "web.site.create.validate")
	f.Add("*.*.create.plan", "dns.zone.create.plan")
	f.Add("a.[b", "a.b")
	f.Fuzz(func(t *testing.T, pattern, point string) {
		matched := MatchPoint(Point(pattern), Point(point))
		if !IsPattern(Point(pattern)) && matched != (pattern == point) {
			t.Fatalf("%q matched %q", pattern, point)
		}
		_, _, _, _ = ParseKindPoint(Point(point))
		_ = AccountPoint(Point(pattern))
	})
}

// Transfers come from importers, add-ons among them. Whatever one says,
// checking it never panics; what reaches ssh, rsync and IMAP of one that
// passes can't be an option, a second line or a port no socket has; and
// the data of a mounted or adopted one is below where a place of the
// source's pools is mounted.
func FuzzImportTransfer(f *testing.F) {
	f.Add([]byte(`{"item":"share:media","data":"files","method":"adopt","path":"disk1/media"}`))
	f.Add([]byte(`{"item":"site:a","data":"files","method":"rsync","path":"/home/a","ssh":{"host":"old.example.com","user":"root","hostKey":"SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8","key":"ssh.key"}}`))
	f.Add([]byte(`{"item":"site:a","data":"files","method":"rsync","path":"/home/a","ssh":{"host":"old.example.com","user":"-oProxyCommand=touch /tmp/x","hostKey":"SHA256:abc","key":"ssh.key"}}`))
	f.Add([]byte(`{"item":"site:a","data":"files","method":"rsync","path":"/home/a","as":"a","ssh":{"host":"old.example.com","user":"root","hostKey":"SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8","key":"ssh.key"}}`))
	f.Add([]byte(`{"item":"mailbox:jo","data":"mail","method":"imap","imap":{"host":"mail.example.com","port":99999,"username":"jo\r\nA1 LOGOUT"}}`))
	f.Add([]byte(`{"id":"backup","method":"download","http":{"url":"https://old.example.com:2087/x","header":"Authorization","prefix":"whm root:","secret":"apiToken"}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var tr ImportTransfer
		if json.Unmarshal(data, &tr) != nil || tr.Validate() != nil {
			return
		}
		for _, s := range tr.SecretSettings() {
			if !s.Valid() || strings.Contains(string(s), "/") {
				t.Fatalf("a transfer signs in with %q", s)
			}
		}
		lines := slices.Concat([]string{tr.Path, tr.Item, tr.Data, tr.As}, tr.Exclude, tr.Command)
		if tr.As != "" && (tr.Method != TransferRsync || strings.HasPrefix(tr.As, "-") || strings.ContainsFunc(tr.As, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_.-", r)
		})) {
			t.Fatalf("the %s copy would read as %q", tr.Method, tr.As)
		}
		if tr.SSH != nil {
			if strings.HasPrefix(tr.SSH.User, "-") || strings.ContainsAny(tr.SSH.User, "@: ") || !ValidHostKey(tr.SSH.HostKey) || tr.SSH.Port < 0 || tr.SSH.Port > 65535 {
				t.Fatalf("ssh would sign in as %q on port %d checking %q", tr.SSH.User, tr.SSH.Port, tr.SSH.HostKey)
			}
			lines = append(lines, tr.SSH.User, tr.SSH.Host, tr.SSH.HostKey)
		}
		if tr.IMAP != nil {
			if strings.HasPrefix(tr.IMAP.Username, "-") || tr.IMAP.Port < 0 || tr.IMAP.Port > 65535 {
				t.Fatalf("IMAP would sign in as %q on port %d", tr.IMAP.Username, tr.IMAP.Port)
			}
			lines = append(lines, tr.IMAP.Username, tr.IMAP.Host)
		}
		if tr.HTTP != nil {
			lines = append(lines, tr.HTTP.URL, tr.HTTP.Header, tr.HTTP.Prefix)
		}
		for _, s := range lines {
			if strings.ContainsFunc(s, unicode.IsControl) {
				t.Fatalf("a transfer passes on %q", s)
			}
		}
		if tr.Method == TransferMounted || tr.Method == TransferAdopt {
			place, _, _ := strings.Cut(tr.Path, "/")
			p, err := tr.Under(map[string]string{place: "/srv/mig/" + place})
			if err != nil || p != "/srv/mig/"+place && !strings.HasPrefix(p, "/srv/mig/"+place+"/") {
				t.Fatalf("Under = %q, %v", p, err)
			}
		}
	})
}
