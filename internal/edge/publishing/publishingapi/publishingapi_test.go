package publishingapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// signedIn signs every request in as one person.
type signedIn struct{ actor *auth.Actor }

func (s signedIn) Authenticate(context.Context, *http.Request) (*auth.Actor, error) {
	return s.actor.Clone(), nil
}

// keeping is an edge that keeps certificates, as the panel's link to it
// does, and records what it was asked to renew.
type keeping struct {
	*edge.Table
	mu      sync.Mutex
	certs   []edge.Certificate
	renewed []string
	fail    error
}

func (k *keeping) Certificates(context.Context) ([]edge.Certificate, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.certs, nil
}

func (k *keeping) set(certs []edge.Certificate) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.certs = certs
}

func (k *keeping) RouteCertificate(context.Context, store.ID, string) (edge.ExportedCertificate, error) {
	return edge.ExportedCertificate{}, fs.ErrNotExist
}

func (k *keeping) RenewCertificate(_ context.Context, subject string) error {
	if k.fail != nil {
		return k.fail
	}
	k.renewed = append(k.renewed, subject)
	return nil
}

func server(t *testing.T, actor *auth.Actor, router edge.Router) http.Handler {
	t.Helper()
	return serverAuditing(t, actor, router, nil)
}

// serverAuditing is server with an audit log.
func serverAuditing(t *testing.T, actor *auth.Actor, router edge.Router, audit events.AuditLog) http.Handler {
	t.Helper()
	svc := &modules.Services{Authorizer: auth.NewRoleAuthorizer(nil), Edge: router, Audit: audit}
	return api.New(api.Options{Auth: signedIn{actor}, Services: svc, Log: slog.New(slog.DiscardHandler)}).Handler()
}

func do(t *testing.T, h http.Handler, method, path string) (int, []byte) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	out, _ := io.ReadAll(rec.Result().Body)
	return rec.Code, out
}

func person(grants ...auth.Grant) *auth.Actor {
	return &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Source: auth.SourceUI, Grants: grants}
}

// Admins list every certificate the edge serves, with its state, and
// have the edge renew one it obtains itself; others can do neither.
func TestTheEdgesCertificatesAreListedAndRenewed(t *testing.T) {
	site := store.NewID("site")
	expires := time.Now().Add(20 * 24 * time.Hour).UTC().Truncate(time.Second)
	k := &keeping{Table: edge.NewTable(), certs: []edge.Certificate{
		{Subject: "shop.example.com", Names: []string{"shop.example.com"}, Source: "acme", Issuer: "R11", NotAfter: expires, Status: edge.CertValid, Owners: []store.ID{site}, Renewable: true},
		{Subject: "cert_01", Names: []string{"old.example.com"}, Source: "uploaded", Status: edge.CertValid, Owners: []store.ID{site}},
		{Subject: "mail.example.com", Bundle: "svccert_01/bundle", Source: "acme", Status: edge.CertFailed, Error: "rate limited"},
		{Subject: "panel.example.com", Names: []string{"panel.example.com"}, Source: "acme", Status: edge.CertValid, Owners: []store.ID{edge.PanelOwner, site}, Renewable: true},
	}}
	admin := person(auth.Grant{Role: auth.RoleAdmin, Scope: store.ServerScope()})
	h := server(t, admin, k)

	code, body := do(t, h, http.MethodGet, "/api/v1/edge/certificates")
	if code != http.StatusOK {
		t.Fatalf("list = %d %s", code, body)
	}
	var list struct{ Certificates []EdgeCertificate }
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Certificates) != 4 {
		t.Fatalf("listed %+v", list.Certificates)
	}
	if c := list.Certificates[0]; c.Subject != "shop.example.com" || !c.NotAfter.Equal(expires) || c.Status != "valid" || !c.Renewable || c.Owners[0] != site || c.Issuer != "R11" || c.Panel {
		t.Errorf("the site's certificate is listed as %+v", c)
	}
	if c := list.Certificates[2]; c.Bundle != "svccert_01/bundle" || c.Status != "failed" || c.Error != "rate limited" {
		t.Errorf("the service's certificate is listed as %+v", c)
	}
	// The panel's own routes are no resource's: the panel uses it.
	if c := list.Certificates[3]; !c.Panel || !slices.Equal(c.Owners, []store.ID{site}) {
		t.Errorf("the panel's certificate is listed as %+v", c)
	}
	if !slices.Equal(k.certs[3].Owners, []store.ID{edge.PanelOwner, site}) {
		t.Errorf("listing changed what the edge keeps: %v", k.certs[3].Owners)
	}

	// A dry run checks the edge would renew it without asking it to.
	if code, body := do(t, h, http.MethodPost, "/api/v1/edge/certificates/shop.example.com/renew?dryRun=true"); code != http.StatusOK || len(k.renewed) != 0 {
		t.Errorf("a dry run = %d %s, and the edge was asked to renew %v", code, body, k.renewed)
	}
	if code, body := do(t, h, http.MethodPost, "/api/v1/edge/certificates/cert_01/renew?dryRun=true"); code != http.StatusConflict || !strings.Contains(string(body), "edge.not_renewable") {
		t.Errorf("a dry run of one the edge doesn't renew = %d %s", code, body)
	}
	if code, body := do(t, h, http.MethodPost, "/api/v1/edge/certificates/shop.example.com/renew"); code != http.StatusOK || !strings.Contains(string(body), `"subject":"shop.example.com"`) {
		t.Errorf("renew = %d %s", code, body)
	}
	if len(k.renewed) != 1 || k.renewed[0] != "shop.example.com" {
		t.Errorf("the edge was asked to renew %v", k.renewed)
	}
	for subject, want := range map[string]string{
		"cert_01":          "edge.not_renewable",
		"mail.example.com": "edge.no_certificate",
		"nothing.example":  "edge.no_certificate",
	} {
		if code, body := do(t, h, http.MethodPost, "/api/v1/edge/certificates/"+subject+"/renew"); code < 400 || !strings.Contains(string(body), want) {
			t.Errorf("renewing %s = %d %s, not %s", subject, code, body, want)
		}
	}
	if len(k.renewed) != 1 {
		t.Errorf("the edge was asked to renew %v", k.renewed)
	}
	k.fail = errors.New("the edge isn't serving")
	if code, body := do(t, h, http.MethodPost, "/api/v1/edge/certificates/shop.example.com/renew"); code != http.StatusBadGateway || !strings.Contains(string(body), "edge.renew_failed") {
		t.Errorf("a renewal the edge refuses = %d %s", code, body)
	}

	// An account's owner sees no other account's names, nor renews them.
	owner := server(t, person(auth.Grant{Role: auth.RoleOwner, Scope: store.AccountScope(store.NewID("acct"))}), k)
	if code, _ := do(t, owner, http.MethodGet, "/api/v1/edge/certificates"); code != http.StatusForbidden {
		t.Errorf("an owner lists them: %d", code)
	}
	if code, _ := do(t, owner, http.MethodPost, "/api/v1/edge/certificates/shop.example.com/renew"); code != http.StatusForbidden {
		t.Errorf("an owner renews one: %d", code)
	}
}

// Without an edge serving anything there are no certificates, and a
// router that keeps none can't say.
func TestNoEdgeNoCertificates(t *testing.T) {
	admin := person(auth.Grant{Role: auth.RoleAdmin, Scope: store.ServerScope()})
	code, body := do(t, server(t, admin, nil), http.MethodGet, "/api/v1/edge/certificates")
	if code != http.StatusOK || !strings.Contains(string(body), `"certificates":[]`) {
		t.Errorf("no edge = %d %s", code, body)
	}
	if code, body := do(t, server(t, admin, nil), http.MethodPost, "/api/v1/edge/certificates/a.example/renew"); code != http.StatusConflict || !strings.Contains(string(body), "edge.no_edge") {
		t.Errorf("renewing without an edge = %d %s", code, body)
	}
	if code, body := do(t, server(t, admin, edge.NewTable()), http.MethodGet, "/api/v1/edge/certificates"); code != http.StatusServiceUnavailable {
		t.Errorf("a table alone = %d %s", code, body)
	}
}

// follow opens the stream of the edge's certificates and returns its
// answer and each list it sends, in order.
func follow(t *testing.T, h http.Handler) (*http.Response, <-chan []EdgeCertificate) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/edge/certificates/stream", nil)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	sent := make(chan []EdgeCertificate, 8)
	go func() {
		defer close(sent)
		scan := bufio.NewScanner(resp.Body)
		event := ""
		for scan.Scan() {
			line := scan.Text()
			if name, ok := strings.CutPrefix(line, "event: "); ok {
				event = name
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok && event == "certificates" {
				var change EdgeCertificatesChange
				if err := json.Unmarshal([]byte(data), &change); err != nil {
					t.Errorf("an event that isn't the certificates: %s", data)
				}
				sent <- change.Certificates
			}
		}
	}()
	return resp, sent
}

// The stream sends the edge's certificates as it opens and again once the
// edge lists them differently, and nothing while they stay the same.
func TestTheEdgesCertificatesAreFollowed(t *testing.T) {
	every := certificatesEvery
	certificatesEvery = 10 * time.Millisecond
	t.Cleanup(func() { certificatesEvery = every })
	site := store.NewID("site")
	k := &keeping{Table: edge.NewTable(), certs: []edge.Certificate{
		{Subject: "shop.example.com", Names: []string{"shop.example.com"}, Source: "acme", Status: edge.CertObtaining, Owners: []store.ID{site}, Renewable: true},
	}}
	admin := person(auth.Grant{Role: auth.RoleAdmin, Scope: store.ServerScope()})
	resp, sent := follow(t, server(t, admin, k))
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("the stream = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	next := func() []EdgeCertificate {
		t.Helper()
		select {
		case certs, ok := <-sent:
			if !ok {
				t.Fatal("the stream ended")
			}
			return certs
		case <-time.After(10 * time.Second):
			t.Fatal("the stream sent nothing")
		}
		return nil
	}
	if got := next(); len(got) != 1 || got[0].Status != "obtaining" || got[0].Owners[0] != site {
		t.Fatalf("the certificates as the stream opens = %+v", got)
	}

	expires := time.Now().Add(90 * 24 * time.Hour).UTC().Truncate(time.Second)
	k.set([]edge.Certificate{
		{Subject: "shop.example.com", Names: []string{"shop.example.com"}, Source: "acme", Issuer: "R11", NotAfter: expires, Status: edge.CertValid, Owners: []store.ID{site}, Renewable: true},
	})
	if got := next(); len(got) != 1 || got[0].Status != "valid" || !got[0].NotAfter.Equal(expires) || got[0].Issuer != "R11" {
		t.Errorf("the certificates once one is obtained = %+v", got)
	}
	select {
	case certs := <-sent:
		t.Errorf("the stream sent the same certificates again: %+v", certs)
	case <-time.After(20 * certificatesEvery):
	}

	// The panel's own routes are no resource's, on the stream as in the list.
	k.set([]edge.Certificate{
		{Subject: "shop.example.com", Names: []string{"shop.example.com"}, Source: "acme", Issuer: "R11", NotAfter: expires, Status: edge.CertValid, Owners: []store.ID{site, edge.PanelOwner}, Renewable: true},
	})
	if got := next(); len(got) != 1 || !got[0].Panel || !slices.Equal(got[0].Owners, []store.ID{site}) {
		t.Errorf("the certificates once the panel uses one = %+v", got)
	}

	k.set(nil)
	if got := next(); len(got) != 0 {
		t.Errorf("the certificates once the edge serves none = %+v", got)
	}
}

// Only who may list the certificates follows them, and a router that keeps
// none can't be followed; without an edge there are none to follow.
func TestFollowingTheEdgesCertificatesIsAuthorized(t *testing.T) {
	k := &keeping{Table: edge.NewTable()}
	owner := person(auth.Grant{Role: auth.RoleOwner, Scope: store.AccountScope(store.NewID("acct"))})
	if resp, _ := follow(t, server(t, owner, k)); resp.StatusCode != http.StatusForbidden {
		t.Errorf("an owner follows them: %d", resp.StatusCode)
	}
	admin := person(auth.Grant{Role: auth.RoleAdmin, Scope: store.ServerScope()})
	if resp, _ := follow(t, server(t, admin, edge.NewTable())); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("following a table alone = %d", resp.StatusCode)
	}
	resp, sent := follow(t, server(t, admin, nil))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("following without an edge = %d", resp.StatusCode)
	}
	select {
	case certs, ok := <-sent:
		if !ok || len(certs) != 0 {
			t.Errorf("without an edge the stream sent %+v (%v)", certs, ok)
		}
	case <-time.After(10 * time.Second):
		t.Error("without an edge the stream sent nothing")
	}
}

// Every renewal asked for is in the audit log, with the certificate and
// the names it is for, and so is every one that couldn't start, with why;
// a dry run changes nothing and records nothing.
func TestRenewalsAreAudited(t *testing.T) {
	site := store.NewID("site")
	k := &keeping{Table: edge.NewTable(), certs: []edge.Certificate{
		{Subject: "shop.example.com", Names: []string{"shop.example.com"}, Source: "acme", Status: edge.CertValid, Owners: []store.ID{site}, Renewable: true},
		{Subject: "cert_01", Names: []string{"old.example.com"}, Source: "uploaded", Status: edge.CertValid},
	}}
	admin := person(auth.Grant{Role: auth.RoleAdmin, Scope: store.ServerScope()})
	log := events.NewMemory(100)
	h := serverAuditing(t, admin, k, log)
	records := func() []events.AuditRecord {
		t.Helper()
		out, _, err := log.QueryAudit(context.Background(), events.Query{Types: []string{"core.certificate.renew"}, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	if code, body := do(t, h, http.MethodPost, "/api/v1/edge/certificates/shop.example.com/renew?dryRun=true"); code != http.StatusOK {
		t.Fatalf("a dry run = %d %s", code, body)
	}
	if code, _ := do(t, h, http.MethodPost, "/api/v1/edge/certificates/cert_01/renew?dryRun=true"); code != http.StatusConflict {
		t.Fatalf("a dry run of one the edge doesn't renew = %d", code)
	}
	if got := records(); len(got) != 0 {
		t.Fatalf("dry runs recorded %+v", got)
	}

	if code, body := do(t, h, http.MethodPost, "/api/v1/edge/certificates/shop.example.com/renew"); code != http.StatusOK {
		t.Fatalf("renew = %d %s", code, body)
	}
	got := records()
	if len(got) != 1 {
		t.Fatalf("records = %+v", got)
	}
	r := got[0]
	if r.Outcome != events.OutcomeSuccess || r.Actor.ID != admin.ID || r.Scope != store.ServerScope() || !strings.Contains(r.Summary, "shop.example.com") {
		t.Errorf("the renewal is recorded as %+v", r)
	}
	var details struct {
		Subject string
		Names   []string
		Owners  []store.ID
	}
	if err := json.Unmarshal(r.Details, &details); err != nil || details.Subject != "shop.example.com" || len(details.Owners) != 1 || details.Owners[0] != site {
		t.Errorf("the record's details: %s, %v", r.Details, err)
	}

	k.fail = errors.New("the edge isn't serving")
	if code, _ := do(t, h, http.MethodPost, "/api/v1/edge/certificates/shop.example.com/renew"); code != http.StatusBadGateway {
		t.Fatalf("a renewal the edge refuses = %d", code)
	}
	if code, _ := do(t, h, http.MethodPost, "/api/v1/edge/certificates/cert_01/renew"); code != http.StatusConflict {
		t.Fatalf("renewing one the edge doesn't renew = %d", code)
	}
	got = records()
	if len(got) != 3 {
		t.Fatalf("records = %+v", got)
	}
	for _, r := range got[:2] {
		if r.Outcome != events.OutcomeFailed || r.Reason == "" {
			t.Errorf("a renewal that couldn't start is recorded as %+v", r)
		}
	}
	if !strings.Contains(got[0].Summary, "cert_01") || !strings.Contains(got[1].Reason, "the edge isn't serving") {
		t.Errorf("the failures are recorded as %+v", got[:2])
	}
}
