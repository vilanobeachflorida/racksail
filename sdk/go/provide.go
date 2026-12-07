package addon

import (
	"context"
	"encoding/json"
	"net/url"
	"time"
)

// Method is one method of a capability: it gets the provider's settings,
// as an admin saved them with its secret filled in, and what the method
// takes, and returns what it answers with.
type Method func(ctx context.Context, settings, input json.RawMessage) (any, error)

// Capability names, as the manifest lists them under provides, of the
// capabilities with typed helpers. Others, such as importer, take Provide
// and the bodies spec/addon-protocol.json describes.
const (
	CapabilityDNS          = "dns"
	CapabilityAuthProvider = "auth-provider"
	CapabilityMFA          = "mfa"
	CapabilityNotifier     = "notifier"
	CapabilityAI           = "ai"
	CapabilityBilling      = "billing"
	CapabilityFailoverIP   = "failover-ip"
)

// DNSRecord is a record as a DNS provider holds it.
type DNSRecord struct {
	// Name is fully qualified, without the final dot.
	Name string `json:"name"`
	// Type is A, AAAA, CNAME, ALIAS, MX, TXT, SRV, CAA, NS, PTR, TLSA,
	// HTTPS, SVCB or DS.
	Type string `json:"type"`
	// TTL is in seconds; the zone's default when zero.
	TTL uint32 `json:"ttl,omitempty"`
	// Value is the record's data as a zone file writes it, names without
	// the final dot and TXT text without quotes.
	Value string `json:"value"`
}

// DNSRecordSet is the records of one name and type.
type DNSRecordSet struct {
	Name   string   `json:"name"`
	Type   string   `json:"type"`
	TTL    uint32   `json:"ttl,omitempty"`
	Values []string `json:"values"`
}

// DNSProvider is a DNS service outside Racksail holding zones, which the
// DNS module keeps zones' records at and dynamic DNS keeps names current
// at. Names are fully qualified, in lowercase, without the final dot.
type DNSProvider interface {
	// Zones lists the zones the provider's account holds.
	Zones(ctx context.Context) ([]string, error)
	// Records lists every record of a zone.
	Records(ctx context.Context, zone string) ([]DNSRecord, error)
	// SetRecords makes the records of one name and type in a zone the
	// values given, replacing what is there; no values removes them.
	SetRecords(ctx context.Context, zone string, set DNSRecordSet) error
}

// ProvideDNS provides the dns capability: open connects to the service
// with the settings an admin saved, and the methods the panel calls go to
// what it returns.
func (a *Addon) ProvideDNS(open func(ctx context.Context, settings json.RawMessage) (DNSProvider, error)) {
	a.Provide(CapabilityDNS, "zones", func(ctx context.Context, settings, _ json.RawMessage) (any, error) {
		p, err := open(ctx, settings)
		if err != nil {
			return nil, err
		}
		zones, err := p.Zones(ctx)
		if zones == nil {
			zones = []string{}
		}
		return map[string]any{"zones": zones}, err
	})
	a.Provide(CapabilityDNS, "records", func(ctx context.Context, settings, input json.RawMessage) (any, error) {
		var in struct {
			Zone string `json:"zone"`
		}
		if err := decodeStrict(input, &in, "the records call"); err != nil {
			return nil, err
		}
		p, err := open(ctx, settings)
		if err != nil {
			return nil, err
		}
		records, err := p.Records(ctx, in.Zone)
		if records == nil {
			records = []DNSRecord{}
		}
		return map[string]any{"records": records}, err
	})
	a.Provide(CapabilityDNS, "set-records", func(ctx context.Context, settings, input json.RawMessage) (any, error) {
		var in struct {
			Zone string       `json:"zone"`
			Set  DNSRecordSet `json:"set"`
		}
		if err := decodeStrict(input, &in, "the set-records call"); err != nil {
			return nil, err
		}
		p, err := open(ctx, settings)
		if err != nil {
			return nil, err
		}
		return struct{}{}, p.SetRecords(ctx, in.Zone, in.Set)
	})
}

// Identity is who a sign-in provider says someone is. Subject never
// changes for the person at the provider, unlike a username or an email
// address.
type Identity struct {
	Subject  string   `json:"subject"`
	Username string   `json:"username,omitempty"`
	Name     string   `json:"name,omitempty"`
	Email    string   `json:"email,omitempty"`
	Groups   []string `json:"groups,omitempty"`
	// SignedInAt is when the person last signed in at the provider, as an
	// OpenID Connect ID token's auth_time says, for providers that know.
	// The panel checks it when someone confirms it's them there.
	SignedInAt time.Time `json:"signedInAt,omitzero"`
}

// SignIn is what a sign-in provider answers: who the person is, or a
// refusal, such as a wrong password, with the reason the person is shown.
type SignIn struct {
	Identity *Identity `json:"identity,omitempty"`
	Refused  bool      `json:"refused,omitempty"`
	Reason   string    `json:"reason,omitempty"`
}

// Refuse is a sign-in refused for a reason.
func Refuse(reason string) SignIn { return SignIn{Refused: true, Reason: reason} }

// PasswordSignIn is a sign-in provider that checks usernames and passwords
// people type on the panel's own sign-in screen, such as a directory.
type PasswordSignIn interface {
	CheckPassword(ctx context.Context, username, password string) (SignIn, error)
}

// RedirectSignIn is a sign-in provider that signs people in on its own
// page. The panel keeps the state Begin returns until the browser comes
// back to callback, and hands it to Complete.
type RedirectSignIn interface {
	Begin(ctx context.Context, callback string) (redirect string, state []byte, err error)
	Complete(ctx context.Context, state []byte, callback string, query url.Values) (SignIn, error)
}

// FreshRedirectSignIn is a RedirectSignIn that can have the person sign in
// again on its page, rather than let a session they still have there
// answer for them, which the panel asks for when someone confirms it's them
// there. Complete then says when they signed in, in Identity.SignedInAt;
// the panel refuses an identity that doesn't.
type FreshRedirectSignIn interface {
	RedirectSignIn
	BeginFresh(ctx context.Context, callback string) (redirect string, state []byte, err error)
}

// ProvideSignIn provides the auth-provider capability with a provider that
// open returns, which must be a PasswordSignIn or a RedirectSignIn; the
// panel asks which with describe, and learns whether it is also a
// FreshRedirectSignIn. Errors are for a provider that couldn't answer or
// settings that can't work; a wrong password is a refusal.
func (a *Addon) ProvideSignIn(open func(ctx context.Context, settings json.RawMessage) (any, error)) {
	a.Provide(CapabilityAuthProvider, "describe", func(ctx context.Context, settings, _ json.RawMessage) (any, error) {
		p, err := open(ctx, settings)
		if err != nil {
			return nil, err
		}
		switch p.(type) {
		case PasswordSignIn:
			return map[string]any{"method": "password"}, nil
		case FreshRedirectSignIn:
			return map[string]any{"method": "redirect", "fresh": true}, nil
		case RedirectSignIn:
			return map[string]any{"method": "redirect"}, nil
		}
		return nil, Invalid("the provider signs in neither with a password nor on its own page")
	})
	a.Provide(CapabilityAuthProvider, "check-password", func(ctx context.Context, settings, input json.RawMessage) (any, error) {
		var in struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := decodeStrict(input, &in, "the check-password call"); err != nil {
			return nil, err
		}
		p, err := open(ctx, settings)
		if err != nil {
			return nil, err
		}
		pw, ok := p.(PasswordSignIn)
		if !ok {
			return nil, Invalid("the provider doesn't check passwords; it signs in on its own page")
		}
		return pw.CheckPassword(ctx, in.Username, in.Password)
	})
	a.Provide(CapabilityAuthProvider, "begin", func(ctx context.Context, settings, input json.RawMessage) (any, error) {
		var in struct {
			Callback string `json:"callback"`
			Fresh    bool   `json:"fresh"`
		}
		if err := decodeStrict(input, &in, "the begin call"); err != nil {
			return nil, err
		}
		p, err := open(ctx, settings)
		if err != nil {
			return nil, err
		}
		rd, ok := p.(RedirectSignIn)
		if !ok {
			return nil, Invalid("the provider doesn't sign in on its own page; it checks passwords")
		}
		begin := rd.Begin
		if in.Fresh {
			fr, ok := p.(FreshRedirectSignIn)
			if !ok {
				return nil, Invalid("the provider can't ask people to sign in again")
			}
			begin = fr.BeginFresh
		}
		redirect, state, err := begin(ctx, in.Callback)
		if err != nil {
			return nil, err
		}
		return map[string]any{"redirect": redirect, "state": state}, nil
	})
	a.Provide(CapabilityAuthProvider, "complete", func(ctx context.Context, settings, input json.RawMessage) (any, error) {
		var in struct {
			State    []byte     `json:"state"`
			Callback string     `json:"callback"`
			Query    url.Values `json:"query"`
		}
		if err := decodeStrict(input, &in, "the complete call"); err != nil {
			return nil, err
		}
		p, err := open(ctx, settings)
		if err != nil {
			return nil, err
		}
		rd, ok := p.(RedirectSignIn)
		if !ok {
			return nil, Invalid("the provider doesn't sign in on its own page; it checks passwords")
		}
		return rd.Complete(ctx, in.State, in.Callback, in.Query)
	})
}

// MFAUser is who a second step checks.
type MFAUser struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Name     string `json:"name,omitempty"`
	Email    string `json:"email,omitempty"`
}

// MFAChallenge is what a second step asks of the person: a prompt, whether
// they type an answer, and what the panel keeps for the answer's check.
type MFAChallenge struct {
	Prompt string `json:"prompt"`
	Input  bool   `json:"input"`
	State  []byte `json:"state,omitempty"`
}

// Results of checking a second step.
const (
	MFAPassed  = "passed"
	MFAPending = "pending"
	MFAFailed  = "failed"
)

// SecondStep is a second step for signing in, such as a push to a phone.
type SecondStep interface {
	Challenge(ctx context.Context, user MFAUser) (MFAChallenge, error)
	// Verify returns MFAPassed, MFAPending while the person hasn't
	// answered yet, or MFAFailed.
	Verify(ctx context.Context, user MFAUser, state []byte, response string) (string, error)
}

// ProvideSecondStep provides the mfa capability.
func (a *Addon) ProvideSecondStep(open func(ctx context.Context, settings json.RawMessage) (SecondStep, error)) {
	a.Provide(CapabilityMFA, "challenge", func(ctx context.Context, settings, input json.RawMessage) (any, error) {
		var in struct {
			User MFAUser `json:"user"`
		}
		if err := decodeStrict(input, &in, "the challenge call"); err != nil {
			return nil, err
		}
		s, err := open(ctx, settings)
		if err != nil {
			return nil, err
		}
		return s.Challenge(ctx, in.User)
	})
	a.Provide(CapabilityMFA, "verify", func(ctx context.Context, settings, input json.RawMessage) (any, error) {
		var in struct {
			User     MFAUser `json:"user"`
			State    []byte  `json:"state"`
			Response string  `json:"response"`
		}
		if err := decodeStrict(input, &in, "the verify call"); err != nil {
			return nil, err
		}
		s, err := open(ctx, settings)
		if err != nil {
			return nil, err
		}
		result, err := s.Verify(ctx, in.User, in.State, in.Response)
		if err != nil {
			return nil, err
		}
		if result != MFAPassed && result != MFAPending && result != MFAFailed {
			return nil, Failed("the second step answered %q, which is neither passed, pending nor failed", result)
		}
		return map[string]string{"result": result}, nil
	})
}

// Event is something that happened in the panel, as notifications carry
// it.
type Event struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Time      time.Time       `json:"time"`
	Severity  string          `json:"severity"`
	Subject   string          `json:"subject,omitempty"`
	Kind      string          `json:"kind,omitempty"`
	Scope     Scope           `json:"scope"`
	Actor     *Actor          `json:"actor,omitempty"`
	ChangeSet string          `json:"changeSet,omitempty"`
	Job       string          `json:"job,omitempty"`
	Message   string          `json:"message"`
	Data      json.RawMessage `json:"data,omitempty"`
}

// Message is a notification to deliver.
type Message struct {
	// ID is the same on every attempt to deliver the message, so repeats
	// can be dropped.
	ID    string `json:"id,omitempty"`
	Title string `json:"title"`
	Body  string `json:"body"`
	// Severity is info, notice, warning, error or critical.
	Severity    string    `json:"severity"`
	URL         string    `json:"url,omitempty"`
	ActionLabel string    `json:"actionLabel,omitempty"`
	Event       *Event    `json:"event,omitempty"`
	Digest      []Message `json:"digest,omitempty"`
	Locale      string    `json:"locale,omitempty"`
	Theme       string    `json:"theme,omitempty"`
	Brand       string    `json:"brand,omitempty"`
	ReplyTo     string    `json:"replyTo,omitempty"`
}

// Notifier delivers notifications to one destination.
type Notifier interface {
	Send(ctx context.Context, msg Message) error
}

// ProvideNotifier provides the notifier capability: people pick the add-on
// as a notification channel, and the panel sends it messages.
func (a *Addon) ProvideNotifier(open func(ctx context.Context, settings json.RawMessage) (Notifier, error)) {
	a.Provide(CapabilityNotifier, "send", func(ctx context.Context, settings, input json.RawMessage) (any, error) {
		var msg Message
		if err := json.Unmarshal(input, &msg); err != nil {
			return nil, Invalid("the message can't be read: %v", err)
		}
		n, err := open(ctx, settings)
		if err != nil {
			return nil, err
		}
		return struct{}{}, n.Send(ctx, msg)
	})
}
