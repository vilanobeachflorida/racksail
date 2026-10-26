package main

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/notify"
)

// submission is where a mail module would have the panel submit its mail,
// with every field set.
var submission = capabilities.MailSubmission{
	Host: "localhost", Port: 587, Security: capabilities.SubmissionSTARTTLS,
	Username: "racksail", Password: "a secret of the mail module's",
	From: "racksail@server.example.com", FromName: "Acme Hosting", HELO: "server.example.com",
}

// The panel's mail goes out through the server's own mail server while the
// module that runs it is on, as it says where to submit it: no relay at all
// without it, the submission as it is with it, and its failure as the
// reason email can't go out.
func TestLocalRelayFollowsTheMailModule(t *testing.T) {
	ctx := context.Background()
	mail := capabilitiestest.Mail{Server: submission}
	e := modulestest.New(t, modulestest.Options{}, modulestest.StandIn("mail", capabilities.Mail.Provide(mail)))
	if relay, err := localRelay(ctx, e.Capabilities); relay != nil || err != nil {
		t.Fatalf("with the mail module off = %+v, %v", relay, err)
	}
	e.TurnOn(t, "mail")
	relay, err := localRelay(ctx, e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	want := &notify.Relay{
		Host: "localhost", Port: 587, Security: notify.SecuritySTARTTLS, Username: "racksail", Password: "a secret of the mail module's",
		From: "racksail@server.example.com", FromName: "Acme Hosting", HELO: "server.example.com",
	}
	if !reflect.DeepEqual(relay, want) {
		t.Errorf("relay = %+v, want %+v", relay, want)
	}
	// Every field of a submission reaches the relay, so one added to it
	// without being carried over fails here.
	got := reflect.ValueOf(*relay)
	from := reflect.ValueOf(submission)
	for i := 0; i < from.NumField(); i++ {
		name := from.Type().Field(i).Name
		field := got.FieldByName(name)
		if !field.IsValid() || !reflect.DeepEqual(field.Interface(), from.Field(i).Interface()) {
			t.Errorf("the relay's %s isn't the submission's %v", name, from.Field(i).Interface())
		}
	}
	e.TurnOff(t, "mail")
	if relay, err := localRelay(ctx, e.Capabilities); relay != nil || err != nil {
		t.Errorf("with the mail module turned off = %+v, %v", relay, err)
	}

	// A mail module that can't take the panel's mail says why.
	broken := capabilitiestest.Mail{Err: errors.New("postfix isn't running")}
	e = modulestest.New(t, modulestest.Options{}, modulestest.StandIn("mail", capabilities.Mail.Provide(broken)))
	e.TurnOn(t, "mail")
	if relay, err := localRelay(ctx, e.Capabilities); relay != nil || err == nil || !strings.Contains(err.Error(), "postfix isn't running") {
		t.Errorf("a failing submission = %+v, %v", relay, err)
	}
	// Nothing on the server provides it: email waits for a relay.
	if relay, err := localRelay(ctx, capabilities.NewRegistry(capabilities.Options{})); relay != nil || err != nil {
		t.Errorf("with nothing providing it = %+v, %v", relay, err)
	}
}

// switchableMail is a fake of mail.sending whose answer a test changes.
type switchableMail struct {
	mu   sync.Mutex
	Mail capabilitiestest.Mail
}

func (m *switchableMail) Submission(ctx context.Context) (capabilities.MailSubmission, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Mail.Submission(ctx)
}

func (m *switchableMail) set(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Mail.Err = err
}

// The panel's notifications ask the capability registry its core keeps,
// so a module that provides mail.sending is where their email goes while
// no relay is set up, signed with the brand's name when it gives none.
func TestTheCoreSendsThroughTheLocalRelay(t *testing.T) {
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
	env := d.core.services.Notify.Env()
	caps := d.core.services.Capabilities
	// The mail module provides mail.sending, and is off.
	if got := caps.Providers(capabilities.Mail.Name()); !reflect.DeepEqual(got, []string{"mail"}) {
		t.Fatalf("mail.sending is provided by %v, want the mail module", got)
	}
	if relay, err := env.Relay(ctx); relay != nil || err != nil {
		t.Fatalf("with the mail module off = %+v, %v", relay, err)
	}
	// A fake whose answer the test changes takes its place.
	caps.Remove("mail")
	if relay, err := env.Relay(ctx); relay != nil || err != nil {
		t.Fatalf("with nothing providing mail.sending = %+v, %v", relay, err)
	}
	unnamed := submission
	unnamed.FromName = ""
	mail := &switchableMail{Mail: capabilitiestest.Mail{Server: unnamed}}
	// The mail module is off, so what it provides waits for it.
	if err := caps.Add("mail", capabilities.Mail.Provide(mail)); err != nil {
		t.Fatal(err)
	}
	if relay, err := env.Relay(ctx); relay != nil || err != nil {
		t.Fatalf("with the mail module off = %+v, %v", relay, err)
	}
	// Any module that is on stands in for it; network always is, once the
	// panel has turned it on as it started.
	for deadline := time.Now().Add(30 * time.Second); !d.core.manager.State("network").IsOn(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("network is %s", d.core.manager.State("network"))
		}
	}
	caps.Remove("mail")
	if err := caps.Add("network", capabilities.Mail.Provide(mail)); err != nil {
		t.Fatal(err)
	}
	relay, err := env.Relay(ctx)
	if err != nil || relay == nil || relay.Host != "localhost" || relay.Port != 587 || relay.Username != "racksail" || relay.HELO != "server.example.com" {
		t.Fatalf("the local relay = %+v, %v", relay, err)
	}
	if relay.FromName != "Racksail" {
		t.Errorf("the panel's mail is from %q, want the brand's name", relay.FromName)
	}
	mail.set(errors.New("postfix isn't running"))
	if out := d.core.services.Notify.TestRelay(ctx, "ops@example.com", "en"); out.Sent || !strings.Contains(out.Error, "postfix isn't running") {
		t.Errorf("a test email through a mail module that can't take it = %+v", out)
	}
}
