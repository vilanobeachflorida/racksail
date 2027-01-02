package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
)

// sshStub stands in for ssh: it runs the remote command here.
const sshStub = `#!/bin/sh
for last; do :; done
exec sh -c "$last"
`

// installStubs puts stand-ins for programs first on the PATH.
func installStubs(t *testing.T, stubs map[string]string) {
	t.Helper()
	bin := t.TempDir()
	for name, script := range stubs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// upgradeStubs stand in for ssh and for the server's tools, which keep
// their state in $STATE: apt-get marks the package upgraded, the panel says
// that it runs 1.2.4 before that and 1.3.0 after it, unless the test marks
// it stuck, and systemctl reports the services down after the upgrade when
// the test marks them broken.
var upgradeStubs = map[string]string{
	"ssh":        sshStub,
	"cloud-init": "#!/bin/sh\nexit 0\n",
	"curl": `#!/bin/sh
while [ $# -gt 0 ]; do
	case $1 in
	--output) out=$2; shift ;;
	esac
	shift
done
echo package >"$STATE/$(basename "$out")"
`,
	"sudo": `#!/bin/sh
[ "$1" = -n ] && shift
case "$*" in
"cat /var/lib/racksail/setup-code") exec echo abcd-efgh ;;
"racksail status --output json")
	version=1.2.4
	[ ! -e "$STATE/upgraded" ] || [ -e "$STATE/stuck" ] || version=1.3.0
	echo '{"health":{"status":"ok"},"version":{"version":"'$version'"}}'
	exit ;;
esac
exec env "$@"
`,
	"apt-get": `#!/bin/sh
echo "DEBIAN_FRONTEND=$DEBIAN_FRONTEND apt-get $*" >>"$STATE/apt.log"
[ "$1" = update ] && exit 0
touch "$STATE/upgraded"
echo "Setting up racksail"
`,
	"dpkg-query": "#!/bin/sh\necho 'racksail 1.3.0 install ok installed'\n",
	"systemctl": `#!/bin/sh
if [ -e "$STATE/upgraded" ] && [ -e "$STATE/broken" ]; then
	echo failed
	exit 3
fi
echo active
`,
}

func selfSigned(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// testAuthority stands in for a server's own certificate authority.
type testAuthority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newTestAuthority(t *testing.T) *testAuthority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "Racksail on harbour"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testAuthority{cert: cert, key: key}
}

// issue signs a certificate for names and addresses, which the authority's
// own comes with.
func (a *testAuthority) issue(t *testing.T, names ...string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.cert, &key.PublicKey, a.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der, a.cert.Raw}, PrivateKey: key}
}

// upgradeRig starts a panel that runs 1.2.4 until apt-get has run and 1.3.0
// after, with the stubs on the PATH. It serves another certificate then,
// signed by the same authority. Markers in the state directory change what
// happens: "stuck" keeps the panel on 1.2.4, "old" has it without an
// authority until the upgrade, and with a cookie that means nothing to the
// panel after it, "no-authority" has it without one after the upgrade,
// "new-authority" gives it another then, "signed-out" has it forget who
// signed in before, and "broken" stops its services.
func upgradeRig(t *testing.T, markers ...string) (panel, state, logs string) {
	state, logs = t.TempDir(), t.TempDir()
	for _, m := range markers {
		if err := os.WriteFile(filepath.Join(state, m), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	installStubs(t, upgradeStubs)
	t.Setenv("STATE", state)
	has := func(name string) bool {
		_, err := os.Stat(filepath.Join(state, name))
		return err == nil
	}

	cookie := func() string { return auth.CookieName(auth.SessionCookie, !has("old") || has("upgraded")) }
	var password string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/auth/setup":
			fmt.Fprint(w, `{"required":true}`)
		case "POST /api/v1/auth/setup":
			var admin map[string]string
			if json.NewDecoder(r.Body).Decode(&admin); admin["code"] != "abcd-efgh" || admin["username"] != "admin" || has("upgraded") {
				http.Error(w, "that isn't right", http.StatusUnauthorized)
				return
			}
			password = admin["password"]
			http.SetCookie(w, &http.Cookie{Name: cookie(), Value: "first", Path: "/", Secure: true, HttpOnly: true})
			fmt.Fprint(w, `{"signedIn":true}`)
		case "POST /api/v1/auth/sign-in":
			var admin map[string]string
			if json.NewDecoder(r.Body).Decode(&admin); admin["username"] != "admin" || admin["password"] != password || has("signed-out") {
				http.Error(w, "nobody here has that password", http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: cookie(), Value: "first", Path: "/", Secure: true, HttpOnly: true})
			fmt.Fprint(w, `{"signedIn":true}`)
		case "GET /api/v1/session":
			if c, err := r.Cookie(cookie()); err != nil || c.Value != "first" || has("upgraded") && has("signed-out") {
				http.Error(w, "sign in first", http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"user":{"username":"admin"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	authority := newTestAuthority(t)
	before, after := authority.issue(t, "127.0.0.1"), authority.issue(t, "127.0.0.1")
	if has("old") {
		before = selfSigned(t)
	}
	if has("no-authority") {
		after = selfSigned(t)
	}
	if has("new-authority") {
		after = newTestAuthority(t).issue(t, "127.0.0.1")
	}
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{before},
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			if has("upgraded") {
				return &tls.Config{Certificates: []tls.Certificate{after}}, nil
			}
			return nil, nil
		},
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.URL, state, logs
}

func TestUpgrade(t *testing.T) {
	server := SSH{Key: "unused", Port: 22, User: "admin"}
	const url = "http://10.0.2.2:8080/racksail.deb"

	panel, state, logs := upgradeRig(t)
	if err := upgrade(context.Background(), server, panel, url, "1.3.0", 10*time.Second, logs); err != nil {
		t.Fatal(err)
	}
	apt, _ := os.ReadFile(filepath.Join(state, "apt.log"))
	want := "DEBIAN_FRONTEND=noninteractive apt-get update -o DPkg::Lock::Timeout=600\n" +
		"DEBIAN_FRONTEND=noninteractive apt-get install --yes --no-install-recommends -o DPkg::Lock::Timeout=600 /tmp/racksail.deb\n"
	if string(apt) != want {
		t.Errorf("apt-get ran as\n%s\nwant\n%s", apt, want)
	}
	if _, err := os.Stat(filepath.Join(state, "racksail.deb")); err != nil {
		t.Error("the package wasn't downloaded from the harness")
	}
	out, _ := os.ReadFile(filepath.Join(logs, "apt-upgrade.txt"))
	if !strings.Contains(string(out), "Setting up racksail") || !strings.Contains(string(out), "racksail 1.3.0 install ok installed") {
		t.Errorf("apt's output isn't in the logs: %q", out)
	}

	// Devices could trust nothing but the panel's own certificate before
	// servers had an authority, which this upgrade gives this one, and the
	// admin has to sign in again.
	panel, _, logs = upgradeRig(t, "old")
	if err := upgrade(context.Background(), server, panel, url, "1.3.0", 10*time.Second, logs); err != nil {
		t.Errorf("an old server must get a certificate authority, and keep its admin's password: %v", err)
	}

	failures := []struct {
		markers []string
		version string
		timeout time.Duration
		want    string
	}{
		{[]string{"broken"}, "1.3.0", 10 * time.Second, "after the upgrade: not all of Racksail's services are enabled and running"},
		{[]string{"old", "signed-out"}, "1.3.0", 10 * time.Second, "so the panel's state didn't carry over: signing in again: POST /auth/sign-in: 401"},
		{[]string{"new-authority"}, "1.3.0", 10 * time.Second, "has another certificate authority after the upgrade"},
		{[]string{"no-authority"}, "1.3.0", 10 * time.Second, "no authority behind the panel's certificate"},
		{[]string{"signed-out"}, "1.3.0", 10 * time.Second, "whoever was signed in isn't any more after the upgrade"},
		{[]string{"stuck"}, "1.3.0", 3 * time.Second, "didn't come back on 1.3.0 (last answer: version 1.2.4)"},
		{nil, "1.2.4", 10 * time.Second, "isn't older than 1.2.4"},
	}
	for _, tc := range failures {
		panel, state, logs := upgradeRig(t, tc.markers...)
		err := upgrade(context.Background(), server, panel, url, tc.version, tc.timeout, logs)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: the upgrade must fail with %q: %v", tc.markers, tc.want, err)
		}
		if tc.version == "1.2.4" {
			if _, err := os.Stat(filepath.Join(state, "apt.log")); err == nil {
				t.Error("nothing may be installed when the earlier package isn't older")
			}
		}
	}
}
