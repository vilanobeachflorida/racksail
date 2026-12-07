package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"
)

// caller answers like an add-on would, through JSON.
type caller map[string]string

func (c caller) Call(ctx context.Context, method string, in, out any) error {
	if _, err := json.Marshal(in); err != nil {
		return err
	}
	answer, ok := c[method]
	if !ok {
		return errors.New("the add-on has no method " + method)
	}
	return json.Unmarshal([]byte(answer), out)
}

func TestRemoteRedirectProviders(t *testing.T) {
	ctx := context.Background()
	ip, err := RemoteIdentityProvider(ctx, caller{
		MethodDescribe: `{"method":"redirect"}`,
		MethodBegin:    `{"redirect":"https://id.example.com/authorize?state=x","state":"c2F2ZWQ="}`,
		MethodComplete: `{"identity":{"subject":"sub-1","username":"ada","groups":["staff"]}}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	rp, ok := ip.(RedirectProvider)
	if !ok || ip.Method() != MethodRedirect {
		t.Fatalf("a redirect provider came back as %T", ip)
	}
	to, state, err := rp.Begin(ctx, "https://panel.example.com/callback")
	if err != nil || !strings.HasPrefix(to, "https://id.example.com/") || string(state) != "saved" {
		t.Fatalf("begin = %q %q %v", to, state, err)
	}
	id, err := rp.Complete(ctx, state, "https://panel.example.com/callback", url.Values{"code": {"c"}})
	if err != nil || id.Subject != "sub-1" || id.Groups[0] != "staff" {
		t.Errorf("complete = %+v, %v", id, err)
	}

	refused, _ := RemoteIdentityProvider(ctx, caller{
		MethodDescribe: `{"method":"redirect"}`,
		MethodComplete: `{"refused":true,"reason":"you aren't in a group that may sign in here"}`,
	})
	_, err = refused.(RedirectProvider).Complete(ctx, nil, "", nil)
	if !ErrProviderRefused.Is(err) || !strings.Contains(err.Error(), "group") {
		t.Errorf("a refusal = %v", err)
	}
	silent, _ := RemoteIdentityProvider(ctx, caller{MethodDescribe: `{"method":"redirect"}`, MethodComplete: `{}`})
	if _, err := silent.(RedirectProvider).Complete(ctx, nil, "", nil); err == nil {
		t.Error("an answer with neither identity nor refusal was taken")
	}
}

// sent records what an add-on was sent, by method, and answers as caller
// does.
type sent struct {
	caller
	calls map[string]string
}

func (s *sent) Call(ctx context.Context, method string, in, out any) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	s.calls[method] = string(raw)
	return s.caller.Call(ctx, method, in, out)
}

// Only a provider that says it takes fresh is asked for a new sign-in, as
// add-ons built before it refuse what they don't know, and its identity
// says when the person signed in.
func TestRemoteFreshSignIns(t *testing.T) {
	ctx := context.Background()
	answers := caller{
		MethodBegin:    `{"redirect":"https://id.example.com/authorize","state":"c2F2ZWQ="}`,
		MethodComplete: `{"identity":{"subject":"sub-1","signedInAt":"2026-12-06T10:00:00Z"}}`,
	}
	plain := &sent{caller: caller{MethodDescribe: `{"method":"redirect"}`}, calls: map[string]string{}}
	for k, v := range answers {
		plain.caller[k] = v
	}
	ip, err := RemoteIdentityProvider(ctx, plain)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ip.(FreshRedirectProvider); ok {
		t.Fatal("a provider that didn't say it takes fresh can be asked for a new sign-in")
	}
	if _, _, err := ip.(RedirectProvider).Begin(ctx, "https://panel.example.com/callback"); err != nil || plain.calls[MethodBegin] != `{"callback":"https://panel.example.com/callback"}` {
		t.Errorf("begin sent %s, %v", plain.calls[MethodBegin], err)
	}

	fresh := &sent{caller: caller{MethodDescribe: `{"method":"redirect","fresh":true}`}, calls: map[string]string{}}
	for k, v := range answers {
		fresh.caller[k] = v
	}
	ip, err = RemoteIdentityProvider(ctx, fresh)
	if err != nil {
		t.Fatal(err)
	}
	fp, ok := ip.(FreshRedirectProvider)
	if !ok {
		t.Fatalf("a provider that takes fresh came back as %T", ip)
	}
	to, state, err := fp.BeginFresh(ctx, "https://panel.example.com/callback")
	if err != nil || to != "https://id.example.com/authorize" || string(state) != "saved" ||
		fresh.calls[MethodBegin] != `{"callback":"https://panel.example.com/callback","fresh":true}` {
		t.Errorf("a fresh begin = %q %q %v, sent %s", to, state, err, fresh.calls[MethodBegin])
	}
	if _, _, err := fp.Begin(ctx, "https://panel.example.com/callback"); err != nil || fresh.calls[MethodBegin] != `{"callback":"https://panel.example.com/callback"}` {
		t.Errorf("an ordinary begin sent %s, %v", fresh.calls[MethodBegin], err)
	}
	id, err := fp.Complete(ctx, state, "https://panel.example.com/callback", nil)
	if err != nil || !id.SignedInAt.Equal(time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("complete = %+v, %v", id, err)
	}
}

func TestRemotePasswordProviders(t *testing.T) {
	ctx := context.Background()
	ip, err := RemoteIdentityProvider(ctx, caller{
		MethodDescribe:      `{"method":"password"}`,
		MethodCheckPassword: `{"refused":true,"reason":"wrong password"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ip.(PasswordProvider).CheckPassword(ctx, "ada", "x"); !ErrBadCredentials.Is(err) {
		t.Errorf("a refusal = %v", err)
	}
	if _, err := RemoteIdentityProvider(ctx, caller{MethodDescribe: `{"method":"carrier pigeon"}`}); err == nil {
		t.Error("a provider that signs people in some other way was taken")
	}
	if _, err := RemoteIdentityProvider(ctx, caller{}); err == nil {
		t.Error("a provider that can't describe itself was taken")
	}
}

func TestRemoteMFAMethods(t *testing.T) {
	ctx := context.Background()
	user := MFAUser{Username: "ada"}
	for result, want := range map[string]error{"passed": nil, "pending": ErrPending.New(), "failed": ErrBadCode.New()} {
		m := RemoteMFAMethod(caller{
			MethodChallenge: `{"prompt":"Type the code we sent you","input":true,"state":"b25l"}`,
			MethodVerify:    `{"result":"` + result + `"}`,
		})
		ch, err := m.Challenge(ctx, user)
		if err != nil || !ch.Input || string(ch.State) != "one" {
			t.Fatalf("challenge = %+v, %v", ch, err)
		}
		err = m.Verify(ctx, user, ch.State, "123456")
		if (want == nil) != (err == nil) || (want != nil && !errors.Is(err, want)) {
			t.Errorf("%s = %v", result, err)
		}
	}
	if err := RemoteMFAMethod(caller{MethodVerify: `{"result":"maybe"}`}).Verify(ctx, user, nil, ""); err == nil {
		t.Error("an answer that is neither passed, pending nor failed was taken")
	}
}
