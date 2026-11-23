package addon_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
	"github.com/vilanobeachflorida/racksail/sdk/go/addontest"
)

func bare(id string) *addon.Addon {
	return addon.New(addon.Manifest{
		ID: id, Name: "Test " + id, Version: "1.0.0", License: "MIT", Source: "https://example.com/" + id,
		Author: "Example", Description: "A test add-on.",
	})
}

// directory checks passwords against a list.
type directory struct{ users map[string]string }

func (d directory) CheckPassword(ctx context.Context, username, password string) (addon.SignIn, error) {
	if username == "down" {
		return addon.SignIn{}, addon.Failed("the directory can't be reached")
	}
	if want, ok := d.users[username]; !ok || want != password {
		return addon.Refuse("The username or password is wrong."), nil
	}
	return addon.SignIn{Identity: &addon.Identity{Subject: "uid=" + username, Username: username, Groups: []string{"staff"}}}, nil
}

func TestProvideSignInWithPasswords(t *testing.T) {
	a := bare("directory")
	a.ProvideSignIn(func(ctx context.Context, settings json.RawMessage) (any, error) {
		var s struct {
			URL string `json:"url"`
		}
		if err := addon.DecodeSettings(settings, &s); err != nil {
			return nil, err
		}
		return directory{users: map[string]string{"ada": "right"}}, nil
	})
	p := addontest.New(t, a)
	var described map[string]string
	if err := p.Provide("auth-provider", "describe", map[string]string{"url": "ldaps://x"}, nil, &described); err != nil || described["method"] != "password" {
		t.Fatalf("describe = %v, %v", described, err)
	}
	var got addon.SignIn
	if err := p.Provide("auth-provider", "check-password", map[string]string{}, map[string]string{"username": "ada", "password": "right"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Identity == nil || got.Identity.Subject != "uid=ada" || !slices.Equal(got.Identity.Groups, []string{"staff"}) {
		t.Errorf("signed in as %+v", got)
	}
	got = addon.SignIn{}
	if err := p.Provide("auth-provider", "check-password", map[string]string{}, map[string]string{"username": "ada", "password": "wrong"}, &got); err != nil || !got.Refused || got.Identity != nil {
		t.Errorf("a wrong password answered %+v, %v", got, err)
	}
	var f *addontest.Failure
	if err := p.Provide("auth-provider", "check-password", map[string]string{}, map[string]string{"username": "down", "password": "x"}, nil); !errors.As(err, &f) || f.Status != http.StatusBadGateway {
		t.Errorf("a directory that can't be reached answered %v", err)
	}
	if err := p.Provide("auth-provider", "begin", map[string]string{}, map[string]string{"callback": "https://panel.test/cb"}, nil); !errors.As(err, &f) || f.Problem.Code != "addon.invalid" {
		t.Errorf("begin on a password provider answered %v", err)
	}
	if err := p.Provide("auth-provider", "check-password", map[string]string{}, map[string]string{"user": "ada"}, nil); err == nil || !strings.Contains(err.Error(), "user") {
		t.Errorf("a call with a field the method doesn't take answered %v", err)
	}
	if err := p.Provide("auth-provider", "describe", map[string]string{"uri": "x"}, nil, nil); err == nil {
		t.Error("a misspelt setting was ignored")
	}
}

// idp signs people in on its own page.
type idp struct{}

func (idp) Begin(ctx context.Context, callback string) (string, []byte, error) {
	return "https://idp.test/authorize?redirect_uri=" + url.QueryEscape(callback), []byte{0, 's', 't'}, nil
}

func (idp) Complete(ctx context.Context, state []byte, callback string, query url.Values) (addon.SignIn, error) {
	if string(state) != "\x00st" || query.Get("code") != "c1" {
		return addon.Refuse("The sign-in didn't come back as it left."), nil
	}
	return addon.SignIn{Identity: &addon.Identity{Subject: "sub-1", Email: "ada@example.com"}}, nil
}

func TestProvideSignInOnTheProvidersPage(t *testing.T) {
	a := bare("idp")
	a.ProvideSignIn(func(context.Context, json.RawMessage) (any, error) { return idp{}, nil })
	p := addontest.New(t, a)
	var described map[string]string
	if err := p.Provide("auth-provider", "describe", map[string]string{}, nil, &described); err != nil || described["method"] != "redirect" {
		t.Fatalf("describe = %v, %v", described, err)
	}
	var began struct {
		Redirect string `json:"redirect"`
		State    string `json:"state"`
	}
	if err := p.Provide("auth-provider", "begin", map[string]string{}, map[string]string{"callback": "https://panel.test/cb"}, &began); err != nil {
		t.Fatal(err)
	}
	if state, _ := base64.StdEncoding.DecodeString(began.State); string(state) != "\x00st" || !strings.HasPrefix(began.Redirect, "https://idp.test/") {
		t.Errorf("began %+v", began)
	}
	var done addon.SignIn
	in := map[string]any{"state": began.State, "callback": "https://panel.test/cb", "query": map[string][]string{"code": {"c1"}}}
	if err := p.Provide("auth-provider", "complete", map[string]string{}, in, &done); err != nil || done.Identity == nil || done.Identity.Email != "ada@example.com" {
		t.Errorf("complete = %+v, %v", done, err)
	}
	in["query"] = map[string][]string{"code": {"other"}}
	done = addon.SignIn{}
	if err := p.Provide("auth-provider", "complete", map[string]string{}, in, &done); err != nil || !done.Refused {
		t.Errorf("a sign-in that came back changed answered %+v, %v", done, err)
	}
}

// push approves a sign-in on a phone.
type push struct{ answered bool }

func (push) Challenge(ctx context.Context, user addon.MFAUser) (addon.MFAChallenge, error) {
	return addon.MFAChallenge{Prompt: "Approve the sign-in on " + user.Username + "'s phone.", State: []byte("push-1")}, nil
}

func (s push) Verify(ctx context.Context, user addon.MFAUser, state []byte, response string) (string, error) {
	switch {
	case string(state) != "push-1":
		return "maybe", nil
	case !s.answered:
		return addon.MFAPending, nil
	}
	return addon.MFAPassed, nil
}

func TestProvideSecondStep(t *testing.T) {
	a := bare("push")
	a.ProvideSecondStep(func(ctx context.Context, settings json.RawMessage) (addon.SecondStep, error) {
		var s struct {
			Answered bool `json:"answered"`
		}
		if err := addon.DecodeSettings(settings, &s); err != nil {
			return nil, err
		}
		return push{answered: s.Answered}, nil
	})
	p := addontest.New(t, a)
	var c addon.MFAChallenge
	user := addon.MFAUser{ID: "user_01", Username: "ada"}
	if err := p.Provide("mfa", "challenge", map[string]any{}, map[string]any{"user": user}, &c); err != nil || c.Prompt != "Approve the sign-in on ada's phone." || string(c.State) != "push-1" || c.Input {
		t.Fatalf("challenge = %+v, %v", c, err)
	}
	for answered, want := range map[bool]string{false: addon.MFAPending, true: addon.MFAPassed} {
		var got map[string]string
		in := map[string]any{"user": user, "state": c.State, "response": ""}
		if err := p.Provide("mfa", "verify", map[string]any{"answered": answered}, in, &got); err != nil || got["result"] != want {
			t.Errorf("verify answered %v, %v; want %s", got, err, want)
		}
	}
	var f *addontest.Failure
	in := map[string]any{"user": user, "state": []byte("other"), "response": ""}
	if err := p.Provide("mfa", "verify", map[string]any{}, in, nil); !errors.As(err, &f) || !strings.Contains(f.Problem.Detail, "neither passed") {
		t.Errorf("a result that is none of the three answered %v", err)
	}
}

// pager keeps the messages it is sent.
type pager struct {
	mu   *sync.Mutex
	sent *[]addon.Message
	to   string
}

func (n pager) Send(ctx context.Context, msg addon.Message) error {
	if n.to == "" {
		return addon.Invalid("the pager needs someone to page")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	*n.sent = append(*n.sent, msg)
	return nil
}

func TestProvideNotifier(t *testing.T) {
	a := bare("pager")
	var mu sync.Mutex
	var sent []addon.Message
	a.ProvideNotifier(func(ctx context.Context, settings json.RawMessage) (addon.Notifier, error) {
		var s struct {
			To string `json:"to"`
		}
		if err := addon.DecodeSettings(settings, &s); err != nil {
			return nil, err
		}
		return pager{mu: &mu, sent: &sent, to: s.To}, nil
	})
	p := addontest.New(t, a)
	msg := addon.Message{ID: "ntf_01", Title: "Disk full", Body: "/srv is full.", Severity: "critical"}
	if err := p.Provide("notifier", "send", map[string]string{"to": "ops"}, msg, nil); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || sent[0].ID != "ntf_01" || sent[0].Severity != "critical" {
		t.Errorf("sent %+v", sent)
	}
	var f *addontest.Failure
	if err := p.Provide("notifier", "send", map[string]string{}, msg, nil); !errors.As(err, &f) || f.Status != http.StatusUnprocessableEntity {
		t.Errorf("settings that can't work answered %v", err)
	}
	if err := p.Provide("dns", "zones", map[string]string{}, nil, nil); err == nil {
		t.Error("a capability the add-on doesn't provide was called")
	}
}
