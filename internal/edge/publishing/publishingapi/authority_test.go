package publishingapi

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/ownca"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// stranger is someone who hasn't signed in.
type stranger struct{}

func (stranger) Authenticate(context.Context, *http.Request) (*auth.Actor, error) { return nil, nil }

// vault keeps secrets in memory, and fails when a test says so.
type vault struct {
	secrets.Store
	server store.ID
	fail   error
	refs   []secrets.Ref
}

func (v *vault) Put(ctx context.Context, ref secrets.Ref, value []byte) error {
	if v.fail != nil {
		return v.fail
	}
	v.refs = append(v.refs, ref)
	return v.Store.Put(ctx, ref, value)
}

// harbour is a server called that at 192.168.1.20, and its authority.
func harbour(t *testing.T) (*ownca.Service, *vault) {
	t.Helper()
	key, err := secrets.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	box, err := secrets.NewBox(key)
	if err != nil {
		t.Fatal(err)
	}
	v := &vault{Store: secrets.NewMemory(box), server: store.NewID("server")}
	ca := started(t, v)
	if err := ca.Refresh(t.Context(), []netip.Addr{netip.MustParseAddr("192.168.1.20")}); err != nil {
		t.Fatal(err)
	}
	return ca, v
}

// started is the panel of a server that keeps its secrets in v.
func started(t *testing.T, v *vault) *ownca.Service {
	return ownca.New(ownca.Options{
		Secrets: v, Owner: func(context.Context) (store.ID, error) { return v.server, nil }, Dir: t.TempDir(),
		Host: func() (string, error) { return "harbour", nil }, Search: func() []string { return []string{"lan"} },
		Log: slog.New(slog.DiscardHandler),
	})
}

// onTheInternet is an address outside the server's networks.
var onTheInternet = netip.MustParseAddr("198.51.100.77")

// serverOf is an API whose server has an authority, for whoever signs in.
func serverOf(who auth.Authenticator, ca *ownca.Service, audit events.AuditLog) http.Handler {
	svc := &modules.Services{Authorizer: auth.NewRoleAuthorizer(nil), OwnCA: ca, Audit: audit}
	return api.New(api.Options{Auth: who, Services: svc, Log: slog.New(slog.DiscardHandler),
		Stranger: func(ip netip.Addr) bool { return ip == onTheInternet }}).Handler()
}

func authorityOf(t *testing.T, h http.Handler) CertificateAuthority {
	t.Helper()
	code, body := do(t, h, http.MethodGet, "/api/v1/edge/authority")
	var out CertificateAuthority
	if err := json.Unmarshal(body, &out); code != http.StatusOK || err != nil {
		t.Fatalf("the authority = %d %s (%v)", code, body, err)
	}
	return out
}

// Whoever opens the panel gets the file that has their device trust it,
// before they sign in, and with it the panel opens without a warning.
func TestADeviceGetsTheAuthoritysFile(t *testing.T) {
	ca, _ := harbour(t)
	outside := serverOf(stranger{}, ca, nil)
	admin := serverOf(signedIn{person(auth.Grant{Role: auth.RoleAdmin, Scope: store.ServerScope()})}, ca, nil)
	st := authorityOf(t, admin)
	if !strings.HasPrefix(st.Name, "Racksail on harbour (") || st.State != ownca.Valid || !st.Panel || !st.FirstDownload.IsZero() || len(st.Uncovered) != 0 ||
		!slices.Contains(st.Names, "192.168.1.20") || !slices.Contains(st.Names, "harbour.lan") {
		t.Errorf("the authority = %+v", st)
	}

	fetchFrom := func(h http.Handler, host string, from netip.Addr) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/edge/authority/file", nil)
		r.Host, r.RemoteAddr = host, netip.AddrPortFrom(from, 50000).String()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	fetch := func(h http.Handler, host string) *httptest.ResponseRecorder {
		return fetchFrom(h, host, netip.MustParseAddr("192.168.1.30"))
	}
	// What the server is called at home is nobody's business on the
	// internet, whatever they say they ask for, nor is it at the panel's
	// name there, where every browser trusts its certificate.
	for _, host := range []string{"panel.example.com", "192.168.1.20:8443", "harbour.lan", "203.0.113.10:8443"} {
		if rec := fetchFrom(outside, host, onTheInternet); rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "CERTIFICATE") {
			t.Errorf("a stranger on the internet gets %d %s at %s", rec.Code, rec.Body, host)
		}
	}
	if rec := fetch(outside, "panel.example.com"); rec.Code != http.StatusUnauthorized {
		t.Errorf("someone at the panel's name gets %d %s", rec.Code, rec.Body)
	}
	if st := authorityOf(t, admin); !st.FirstDownload.IsZero() {
		t.Error("the authority stays as it is for strangers who didn't get its file")
	}
	if rec := fetchFrom(admin, "panel.example.com", onTheInternet); rec.Code != http.StatusOK {
		t.Errorf("an admin on the internet gets %d %s", rec.Code, rec.Body)
	}
	for _, host := range []string{"nas.lan:8443", "harbour", "[fd00::20]:8443", "203.0.113.10:8443"} {
		if rec := fetch(outside, host); rec.Code != http.StatusOK {
			t.Errorf("at %s a device gets %d %s", host, rec.Code, rec.Body)
		}
	}
	rec := fetch(outside, "192.168.1.20:8443")
	if h := rec.Header(); rec.Code != http.StatusOK || h.Get("Content-Type") != "application/x-x509-ca-cert" || h.Get("Content-Disposition") != "inline; filename=racksail-harbour.crt" {
		t.Errorf("the file = %d %v", rec.Code, h)
	}
	file, _ := io.ReadAll(rec.Body)
	if strings.Contains(string(file), "KEY") {
		t.Fatalf("the file holds a key: %s", file)
	}
	if st := authorityOf(t, admin); st.FirstDownload.IsZero() {
		t.Error("nothing says that a device has the file")
	}

	panel := httptest.NewUnstartedServer(outside)
	panel.TLS = &tls.Config{Certificates: []tls.Certificate{*ca.Certificate()}}
	panel.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	panel.StartTLS()
	defer panel.Close()
	trusted := x509.NewCertPool()
	trusted.AppendCertsFromPEM(file)
	for name, roots := range map[string]*x509.CertPool{"a device with the file": trusted, "a device without it": x509.NewCertPool()} {
		c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
		resp, err := c.Get(panel.URL + "/api/v1/version")
		if err == nil {
			resp.Body.Close()
		}
		if opens := err == nil; opens != (roots == trusted) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Only who may see the server's certificates sees what the authority is
// for, and only an admin makes it anew.
func TestTheAuthorityIsTheServers(t *testing.T) {
	ca, _ := harbour(t)
	before := ca.Certificate()
	owner := signedIn{person(auth.Grant{Role: auth.RoleOwner, Scope: store.AccountScope(store.NewID("acct"))})}
	for name, c := range map[string]struct {
		who  auth.Authenticator
		want int
	}{"an account's owner": {owner, http.StatusForbidden}, "a stranger": {stranger{}, http.StatusUnauthorized}} {
		h := serverOf(c.who, ca, nil)
		if code, body := do(t, h, http.MethodGet, "/api/v1/edge/authority"); code != c.want {
			t.Errorf("%s sees it: %d %s", name, code, body)
		}
		if code, body := do(t, h, http.MethodPost, "/api/v1/edge/authority/replace"); code != c.want {
			t.Errorf("%s replaces it: %d %s", name, code, body)
		}
	}
	if ca.Certificate() != before {
		t.Error("the panel's certificate changed")
	}
}

func TestTheAuthorityIsMadeAnew(t *testing.T) {
	ca, v := harbour(t)
	log := events.NewMemory(100)
	h := serverOf(signedIn{person(auth.Grant{Role: auth.RoleAdmin, Scope: store.ServerScope()})}, ca, log)
	if code, _ := do(t, h, http.MethodGet, "/api/v1/edge/authority/file"); code != http.StatusOK {
		t.Fatalf("the file = %d", code)
	}
	records := func() []events.AuditRecord {
		t.Helper()
		out, _, err := log.QueryAudit(t.Context(), events.Query{Types: []string{"core.certificate.replace"}, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	old := authorityOf(t, h)
	if code, body := do(t, h, http.MethodPost, "/api/v1/edge/authority/replace?dryRun=true"); code != http.StatusOK || !strings.Contains(string(body), old.Fingerprint) {
		t.Errorf("a dry run = %d %s", code, body)
	}
	if now := authorityOf(t, h); now.Fingerprint != old.Fingerprint || len(records()) != 0 {
		t.Errorf("a dry run left %+v and %+v", now, records())
	}

	v.fail = errors.New("the disk is full")
	if code, _ := do(t, h, http.MethodPost, "/api/v1/edge/authority/replace"); code < 500 {
		t.Errorf("with nowhere to keep it = %d", code)
	}
	if now := authorityOf(t, h); now.Fingerprint != old.Fingerprint {
		t.Error("the server has an authority nobody kept")
	}
	v.fail = nil
	code, body := do(t, h, http.MethodPost, "/api/v1/edge/authority/replace")
	var made CertificateAuthority
	if err := json.Unmarshal(body, &made); code != http.StatusOK || err != nil {
		t.Fatalf("replacing it = %d %s (%v)", code, body, err)
	}
	if made.Fingerprint == old.Fingerprint || !made.FirstDownload.IsZero() || !slices.Equal(made.Names, old.Names) {
		t.Errorf("the new authority = %+v, after %+v", made, old)
	}
	recs := records()
	if len(recs) != 2 || recs[0].Outcome != events.OutcomeSuccess || recs[1].Outcome != events.OutcomeFailed || recs[1].Reason == "" {
		t.Fatalf("recorded %+v", recs)
	}
	if d := string(recs[0].Details); !strings.Contains(d, old.Fingerprint) || !strings.Contains(d, made.Fingerprint) {
		t.Errorf("recorded with %s", d)
	}
}

// The panel can't read the authority it has once the vault's key is another
// one, and somebody has to say that it may have a new one.
func TestAnAuthorityThatCantBeReadIsMadeAnew(t *testing.T) {
	_, v := harbour(t)
	if err := v.Put(t.Context(), v.refs[0], []byte("{}")); err != nil {
		t.Fatal(err)
	}
	ca := started(t, v)
	if err := ca.Refresh(t.Context(), []netip.Addr{netip.MustParseAddr("192.168.1.20")}); err == nil {
		t.Fatal("the authority was replaced without a word")
	}
	log := events.NewMemory(100)
	h := serverOf(signedIn{person(auth.Grant{Role: auth.RoleAdmin, Scope: store.ServerScope()})}, ca, log)
	if st := authorityOf(t, h); st.State != ownca.Unreadable || st.Name != "" || !st.NotAfter.IsZero() || !st.Panel {
		t.Errorf("the authority = %+v", st)
	}
	if code, body := do(t, h, http.MethodGet, "/api/v1/edge/authority/file"); code != http.StatusNotFound || !strings.Contains(string(body), "edge.no_authority") {
		t.Errorf("its file = %d %s", code, body)
	}
	if code, body := do(t, h, http.MethodPost, "/api/v1/edge/authority/replace?dryRun=true"); code != http.StatusOK {
		t.Errorf("a dry run = %d %s", code, body)
	}
	if code, body := do(t, h, http.MethodPost, "/api/v1/edge/authority/replace"); code != http.StatusOK {
		t.Fatalf("replacing it = %d %s", code, body)
	}
	if st := authorityOf(t, h); st.State != ownca.Valid || !slices.Contains(st.Names, "192.168.1.20") {
		t.Errorf("the new authority = %+v", st)
	}
	recs, _, err := log.QueryAudit(t.Context(), events.Query{Types: []string{"core.certificate.replace"}, Limit: 10})
	if err != nil || len(recs) != 1 || recs[0].Outcome != events.OutcomeSuccess || strings.Contains(string(recs[0].Details), "before") {
		t.Errorf("recorded %+v (%v)", recs, err)
	}
}

// A panel that couldn't make an authority says so.
func TestAServerWithoutAnAuthority(t *testing.T) {
	admin := signedIn{person(auth.Grant{Role: auth.RoleAdmin, Scope: store.ServerScope()})}
	for name, ca := range map[string]*ownca.Service{"without one": nil, "before there is one": ownca.New(ownca.Options{})} {
		h := serverOf(admin, ca, nil)
		for path, method := range map[string]string{"": http.MethodGet, "/file": http.MethodGet, "/replace": http.MethodPost} {
			if code, body := do(t, h, method, "/api/v1/edge/authority"+path); code != http.StatusNotFound || !strings.Contains(string(body), "edge.no_authority") {
				t.Errorf("%s, %s = %d %s", name, path, code, body)
			}
		}
	}
}
