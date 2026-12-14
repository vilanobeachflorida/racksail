package publishingapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/edge"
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
	certs   []edge.Certificate
	renewed []string
	fail    error
}

func (k *keeping) Certificates(context.Context) ([]edge.Certificate, error) { return k.certs, nil }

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
	svc := &modules.Services{Authorizer: auth.NewRoleAuthorizer(nil), Edge: router}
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
	if len(list.Certificates) != 3 {
		t.Fatalf("listed %+v", list.Certificates)
	}
	if c := list.Certificates[0]; c.Subject != "shop.example.com" || !c.NotAfter.Equal(expires) || c.Status != "valid" || !c.Renewable || c.Owners[0] != site || c.Issuer != "R11" {
		t.Errorf("the site's certificate is listed as %+v", c)
	}
	if c := list.Certificates[2]; c.Bundle != "svccert_01/bundle" || c.Status != "failed" || c.Error != "rate limited" {
		t.Errorf("the service's certificate is listed as %+v", c)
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
