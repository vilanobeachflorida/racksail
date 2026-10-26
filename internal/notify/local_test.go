package notify

import (
	"context"
	"encoding/json"
	"mime"
	"net/mail"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// While no relay is set up, email goes out through the server's own mail
// server when there is one, signed with the brand's name, and the relay
// people set up wins once there is one.
func TestLocalRelayWhileNoneIsSetUp(t *testing.T) {
	ctx := context.Background()
	local := newMailServer(t, nil, false)
	offered := true
	p := newPanel(t, Options{BrandName: "Acme Hosting", LocalRelay: func(context.Context) (*Relay, error) {
		if !offered {
			return nil, nil
		}
		return &Relay{Host: "127.0.0.1", Port: local.port(), Security: SecurityNone, From: "racksail@server.example.com"}, nil
	}})
	if out := p.svc.TestRelay(ctx, "ops@example.com", "en"); !out.Sent {
		t.Fatalf("the test email didn't go through the server's own mail server: %+v", out)
	}
	got := local.messages()
	if len(got) != 1 || got[0].from != "racksail@server.example.com" {
		t.Fatalf("messages = %+v", got)
	}
	m, err := mail.ReadMessage(strings.NewReader(got[0].data))
	if err != nil {
		t.Fatal(err)
	}
	if from, _ := new(mime.WordDecoder).DecodeHeader(m.Header.Get("From")); !strings.Contains(from, "Acme Hosting") {
		t.Errorf("From = %q, want the brand's name", from)
	}

	// Without the mail module, there is nothing to send through.
	offered = false
	if out := p.svc.TestRelay(ctx, "ops@example.com", "en"); out.Sent || out.Error == "" {
		t.Errorf("an email went out with no relay at all: %+v", out)
	}

	offered = true
	relay := newMailServer(t, nil, false)
	spec, _ := json.Marshal(RelaySpec{Host: "127.0.0.1", Port: relay.port(), Security: SecurityNone, From: "alerts@acme.example"})
	if cs := p.submit(t, changeset.Change{Op: changeset.OpCreate, Kind: RelayKind.Name(), Scope: store.ServerScope(), Spec: spec}); cs.State != changeset.StateApplied {
		t.Fatalf("relay: %+v", cs.Error)
	}
	if out := p.svc.TestRelay(ctx, "ops@example.com", "en"); !out.Sent {
		t.Fatalf("the relay set up didn't send: %+v", out)
	}
	if n := len(relay.messages()); n != 1 {
		t.Errorf("%d messages went through the relay set up, want 1", n)
	}
	if n := len(local.messages()); n != 1 {
		t.Errorf("the server's own mail server got %d messages once a relay was set up, want the first one only", n)
	}
}
