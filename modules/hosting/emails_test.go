package hosting

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Customer emails are Racksail's words in the customer's language until
// the seller writes its own, for a language or for all of them, and a
// reseller's customers get the server's own words when the reseller has
// none.
func TestEmailWords(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	plan := e.plan(t, store.ServerScope(), starter)
	acct := e.account(t, "acme", "")
	cust := e.customer(t, acct, plan, "jo@example.com")
	sub := e.get(t, cust)
	c, err := e.m.addresseeOf(ctx, e.Store, sub)
	if err != nil {
		t.Fatal(err)
	}
	vars := map[string]any{"plan": "Starter"}
	text, err := e.m.render(ctx, e.Store, c, TemplateWelcome, vars)
	if err != nil || text.Subject != "Your hosting account Account acme is ready" || !strings.HasPrefix(text.Body, "Hello Jo,") ||
		!strings.HasSuffix(text.Body, "Racksail") {
		t.Errorf("Racksail's words = %+v, %v", text, err)
	}
	// A panel without a name people reach is named in words.
	if !strings.Contains(text.Body, "Sign in at the Racksail control panel to set up") {
		t.Errorf("the welcome email without the panel's address says:\n%s", text.Body)
	}
	c.panelURL = "https://panel.example.com/"
	if text, _ := e.m.render(ctx, e.Store, c, TemplateWelcome, vars); !strings.Contains(text.Body, "Sign in at https://panel.example.com/ to set up") {
		t.Errorf("the welcome email with the panel's address says:\n%s", text.Body)
	}
	// Meters are named in the email's words, or as their module calls them.
	usage := map[string]any{"what": meterWords(MeterDisk, "Disk space"), "used": "4.5 GiB", "limit": "5 GiB", "percent": 90}
	if text, _ := e.m.render(ctx, e.Store, c, TemplateUsageWarning, usage); text.Subject != "Your account Account acme is close to its disk space limit" {
		t.Errorf("a usage email = %+v", text)
	}
	if got := meterWords("acme.widgets", "Widgets")("de"); got != "Widgets" {
		t.Errorf("a meter the catalog doesn't know = %q", got)
	}

	write := func(spec EmailTemplateSpec) error {
		_, err := e.Submit(t, changeset.Request{Title: "Reword an email", Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: EmailTemplate.Name(), Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
		}}})
		return err
	}
	if err := write(EmailTemplateSpec{Template: TemplateWelcome, Subject: "Welcome aboard, {name}", Body: "You're on {plan}."}); err != nil {
		t.Fatal(err)
	}
	if err := write(EmailTemplateSpec{Template: TemplateWelcome, Locale: "de", Subject: "Willkommen, {name}", Body: "Ihr Tarif: {plan}."}); err != nil {
		t.Fatal(err)
	}
	if err := write(EmailTemplateSpec{Template: TemplateWelcome, Subject: "Again", Body: "Twice"}); !ErrTemplateTaken.Is(err) {
		t.Errorf("a second welcome email for every language: %v", err)
	}
	if err := write(EmailTemplateSpec{Template: TemplateWelcome, Subject: "Hi {nobody}", Body: "x"}); !hasField(err, "spec.subject", ErrTemplateVar) {
		t.Errorf("a variable the email doesn't have: %v", err)
	}
	text, _ = e.m.render(ctx, e.Store, c, TemplateWelcome, vars)
	if text.Subject != "Welcome aboard, Jo" || !strings.Contains(text.Body, "You're on Starter.") {
		t.Errorf("own words = %+v", text)
	}
	c.locale = "de-AT"
	if text, _ = e.m.render(ctx, e.Store, c, TemplateWelcome, vars); text.Subject != "Willkommen, Jo" {
		t.Errorf("own words for the language's base = %+v", text)
	}
	c.locale = "fr"
	if text, _ = e.m.render(ctx, e.Store, c, TemplateWelcome, vars); text.Subject != "Welcome aboard, Jo" {
		t.Errorf("own words for every language = %+v", text)
	}
}

// Every message of the emails and pages is there, and fills in.
func TestMessages(t *testing.T) {
	c, err := Messages()
	if err != nil {
		t.Fatal(err)
	}
	for template, vars := range EmailVars {
		params := map[string]any{}
		for _, v := range vars {
			params[v] = "x"
		}
		params["removeAt"] = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
		for _, part := range []string{"subject", "body"} {
			key := "hosting.email." + template + "." + part
			if got := c.Message(i18n.English, key, params); got == key || strings.Contains(got, "{") {
				t.Errorf("%s = %q", key, got)
			}
		}
	}
	for _, r := range suspensionReasons {
		if key := "hosting.reason." + string(r); c.Message(i18n.English, key, nil) == key {
			t.Errorf("%s is missing", key)
		}
	}
	for _, a := range overLimitActions {
		if key := "hosting.overlimit." + string(a); c.Message(i18n.English, key, nil) == key {
			t.Errorf("%s is missing", key)
		}
	}
}
