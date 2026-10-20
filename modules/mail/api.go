package mail

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// The mail module's operations beyond its kinds': what the screens show
// that isn't a resource, such as the queue, the trace and the reports,
// and the few things done outside the change pipeline.

var tags = []string{"Mail"}

// ErrNotQueued says a message isn't in the queue, or isn't one the caller
// may see.
var ErrNotQueued = i18n.Define("mail.not_queued", http.StatusNotFound, "Message {id} isn't in the mail queue.")

type queueOutput struct {
	Body Queue
}

type messageInput struct {
	QueueID string `path:"queueId" maxLength:"20" doc:"The message's queue ID"`
}

// MessageView is a queued message as the panel shows it.
type MessageView struct {
	ID      string         `json:"id" doc:"The message's queue ID"`
	Queue   string         `json:"queue" doc:"The queue it is in; hold is the quarantine"`
	Sender  string         `json:"sender" doc:"Its envelope sender"`
	To      []string       `json:"to" doc:"Its recipients"`
	Arrived time.Time      `json:"arrived" doc:"When it arrived"`
	Size    int64          `json:"size" doc:"Its size in bytes"`
	Subject string         `json:"subject,omitempty" doc:"Its subject"`
	From    string         `json:"from,omitempty" doc:"Its From header"`
	Headers []HeaderField  `json:"headers" doc:"Its headers, in order"`
	Text    string         `json:"text,omitempty" doc:"The start of its text, at most 64 KB, without attachments"`
	Spam    *SpamVerdict   `json:"spam,omitempty" doc:"What the spam filter made of it, from its headers"`
	Parts   []AttachedPart `json:"parts,omitempty" doc:"Its attachments"`
}

// HeaderField is one header of a message.
type HeaderField struct {
	Name  string `json:"name" doc:"The header's name"`
	Value string `json:"value" doc:"Its value, decoded"`
}

// SpamVerdict is what the spam filter wrote into a message's headers.
type SpamVerdict struct {
	Score   string `json:"score,omitempty" doc:"Its score, as X-Spamd-Result or X-Spam-Score says"`
	Action  string `json:"action,omitempty" doc:"What the filter did"`
	Symbols string `json:"symbols,omitempty" doc:"The rules that matched"`
}

// AttachedPart is an attachment of a message.
type AttachedPart struct {
	Name string `json:"name" doc:"Its file name"`
	Type string `json:"type" doc:"Its media type"`
}

type messageOutput struct {
	Body MessageView
}

type traceInput struct {
	Q     string    `query:"q" maxLength:"320" doc:"A queue ID, a Message-ID, an address or a domain; every message when left out"`
	Since time.Time `query:"since" doc:"Messages since this time; the last day when left out"`
	Limit int       `query:"limit" minimum:"0" maximum:"500" doc:"Most messages to return; 100 when left out"`
}

// Trace is what the message trace found.
type Trace struct {
	Messages []TraceMessage `json:"messages" doc:"The messages, newest first"`
	// Complete says every log line of the time looked at was read.
	Complete bool `json:"complete" doc:"Whether every log line of the time asked about was read; otherwise only the newest were"`
}

type traceOutput struct {
	Body Trace
}

type domainInput struct {
	ID store.ID `path:"id" doc:"The mail domain's ID"`
}

type domainTraceInput struct {
	ID    store.ID  `path:"id" doc:"The mail domain's ID"`
	Q     string    `query:"q" maxLength:"320" doc:"A queue ID, a Message-ID or an address; every message from or to the domain when left out"`
	Since time.Time `query:"since" doc:"Messages since this time; the last day when left out"`
	Limit int       `query:"limit" minimum:"0" maximum:"500" doc:"Most messages to return; 100 when left out"`
}

type reportsInput struct {
	ID    store.ID  `path:"id" doc:"The mail domain's ID"`
	Since time.Time `query:"since" doc:"Reports that ended since this time; the last 30 days when left out"`
	Limit int       `query:"limit" minimum:"0" maximum:"500" doc:"Most reports to return; 100 when left out"`
}

type dmarcOutput struct {
	Body struct {
		Reports []DMARCReport `json:"reports" doc:"The reports, newest first"`
	}
}

type tlsOutput struct {
	Body struct {
		Reports []TLSReport `json:"reports" doc:"The reports, newest first"`
	}
}

type deliverabilityOutput struct {
	Body Deliverability
}

type fixInput struct {
	ID store.ID `path:"id" doc:"The mail domain's ID"`
	api.ChangeParams
	Body struct {
		Fix string `json:"fix" enum:"publish_records,dkim_on,dmarc_quarantine,mta_sts_testing,tls_reports_on" doc:"The fix the checklist offered"`
	}
}

type mailboxInput struct {
	ID store.ID `path:"id" doc:"The mailbox's ID"`
}

type quarantineOutput struct {
	Body struct {
		Messages []QueuedMessage `json:"messages" doc:"The mailbox's messages the spam filter holds, oldest first"`
	}
}

type quarantinedInput struct {
	ID      store.ID `path:"id" doc:"The mailbox's ID"`
	QueueID string   `path:"queueId" maxLength:"20" doc:"The message's queue ID"`
}

type webmailOutput struct {
	Body WebmailSession
}

type profileOutput struct {
	ContentType string `header:"Content-Type"`
	Disposition string `header:"Content-Disposition"`
	Body        []byte
}

// ClientServer is a server mail apps connect to.
type ClientServer struct {
	Protocol string `json:"protocol" enum:"imap,pop3,smtp,sieve" doc:"What the app speaks to it"`
	Host     string `json:"host" doc:"The server's name" example:"mail.example.com"`
	Port     int    `json:"port" doc:"Its port" example:"993"`
	Security string `json:"security" enum:"tls,starttls" doc:"tls for a connection encrypted from the start, starttls for one encrypted once it opens"`
}

// ClientSetup is how mail apps reach a mailbox, for those that don't set
// themselves up from the address alone.
type ClientSetup struct {
	Address  string         `json:"address" doc:"The mailbox"`
	Username string         `json:"username" doc:"What mail apps sign in with: the mailbox's address"`
	Incoming []ClientServer `json:"incoming" doc:"Where apps read the mail, the most secure first"`
	Outgoing []ClientServer `json:"outgoing" doc:"Where apps send mail, the most secure first"`
	Sieve    ClientServer   `json:"sieve" doc:"Where mail apps keep the mailbox's filters, over ManageSieve"`
	// Autoconfig and Autodiscover are where apps find these settings by
	// themselves.
	Autoconfig   string `json:"autoconfig,omitempty" doc:"Where Thunderbird and other apps find these settings by themselves, when the domain publishes them"`
	Autodiscover string `json:"autodiscover,omitempty" doc:"Where Outlook finds them, when the domain publishes them"`
	JMAP         string `json:"jmap,omitempty" doc:"Where JMAP clients connect, when the server offers JMAP"`
	Webmail      string `json:"webmail,omitempty" doc:"Where the mailbox is read in a browser, once webmail is set up"`
}

type clientSetupOutput struct {
	Body ClientSetup
}

// clientSetup works out how mail apps reach a mailbox.
func (m *Module) clientSetup(ctx context.Context, rd store.Reader, mb *store.Object[MailboxSpec, MailboxStatus]) ClientSetup {
	host := m.hostname(ctx, rd)
	out := ClientSetup{
		Address: mb.Spec.Address, Username: mb.Spec.Address,
		Incoming: []ClientServer{
			{Protocol: "imap", Host: host, Port: render.PortIMAPS, Security: "tls"},
			{Protocol: "imap", Host: host, Port: render.PortIMAP, Security: "starttls"},
		},
		Outgoing: []ClientServer{
			{Protocol: "smtp", Host: host, Port: render.PortSubmissions, Security: "tls"},
			{Protocol: "smtp", Host: host, Port: render.PortSubmission, Security: "starttls"},
		},
		Sieve: ClientServer{Protocol: "sieve", Host: host, Port: render.PortSieve, Security: "starttls"},
	}
	if srv, err := serverOf(ctx, rd); err == nil && srv != nil {
		if srv.Spec.Protocols.POP3 {
			out.Incoming = append(out.Incoming,
				ClientServer{Protocol: "pop3", Host: host, Port: render.PortPOP3S, Security: "tls"},
				ClientServer{Protocol: "pop3", Host: host, Port: render.PortPOP3, Security: "starttls"})
		}
		if srv.Spec.Protocols.JMAP {
			out.JMAP = "https://" + host + "/.well-known/jmap"
		}
	}
	d, err := domainOf(ctx, rd, mb.Scope, mb.Spec.Address)
	if err == nil && d != nil && d.Spec.ClientSetup != "off" {
		out.Autoconfig = "https://autoconfig." + d.Spec.Name + "/mail/config-v1.1.xml"
		out.Autodiscover = "https://autodiscover." + d.Spec.Name + "/autodiscover/autodiscover.xml"
	}
	if w, err := webmailOf(ctx, rd); err == nil && w != nil {
		if d != nil && d.Spec.Webmail != "off" {
			out.Webmail = "https://webmail." + d.Spec.Name + "/"
		} else {
			out.Webmail = "https://" + webmailHost(w.Spec, host) + "/"
		}
	}
	return out
}

// SieveView is a mailbox's Sieve scripts as the server has them.
type SieveView struct {
	Scripts []mailauth.SieveScript `json:"scripts" doc:"The mailbox's scripts, with which one runs"`
	Active  string                 `json:"active,omitempty" doc:"The script that runs, as the server has it"`
}

type sieveOutput struct {
	Body SieveView
}

// readServer authorizes reading the server's mail.
func readServer(ctx context.Context, svc *modules.Services) error {
	return api.Authorize(ctx, svc.Authorizer, api.ReadPermission(kindServer), auth.Target{Scope: store.ServerScope()})
}

// readableDomain reads a domain the caller may read.
func readableDomain(ctx context.Context, svc *modules.Services, id store.ID) (*store.Object[DomainSpec, DomainStatus], error) {
	d, err := Domain.Get(ctx, svc.Store, id)
	if err != nil {
		return nil, err
	}
	if err := api.AuthorizeRead(ctx, svc.Authorizer, d.Meta); err != nil {
		return nil, err
	}
	return d, nil
}

// readableMailbox reads a mailbox the caller may read.
func readableMailbox(ctx context.Context, svc *modules.Services, id store.ID) (*store.Object[MailboxSpec, MailboxStatus], error) {
	mb, err := Mailbox.Get(ctx, svc.Store, id)
	if err != nil {
		return nil, err
	}
	if err := api.AuthorizeRead(ctx, svc.Authorizer, mb.Meta); err != nil {
		return nil, err
	}
	return mb, nil
}

// RegisterAPI implements modules.APIProvider.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	m.bind(svc)
	reg := func(op huma.Operation, info api.Info) huma.Operation {
		op.Tags, op.Security = tags, api.Protected
		api.Describe(&op, info)
		return op
	}

	huma.Register(a, reg(huma.Operation{
		OperationID: "listMailQueue", Method: http.MethodGet, Path: api.Prefix + "/mail/queue",
		Summary:     "List the mail queue",
		Description: "The messages waiting in Postfix's queue: those on their way, those that failed and wait to be tried again with why, and those the spam filter holds in quarantine.",
	}, api.Info{Kind: kindServer, Operation: "queue", Permission: string(api.ReadPermission(kindServer)), Risk: store.RiskRead}),
		func(ctx context.Context, _ *struct{}) (*queueOutput, error) {
			if err := readServer(ctx, svc); err != nil {
				return nil, err
			}
			q, err := m.queue(ctx, svc)
			return &queueOutput{Body: q}, err
		})

	huma.Register(a, reg(huma.Operation{
		OperationID: "getMailQueueMessage", Method: http.MethodGet, Path: api.Prefix + "/mail/queue/{queueId}",
		Summary:     "Read a queued message",
		Description: "A message in the queue with its headers, the start of its text and what the spam filter made of it, as the queue and the quarantine show it.",
	}, api.Info{Kind: kindServer, Operation: "queue_message", Permission: string(api.ReadPermission(kindServer)), Risk: store.RiskRead}),
		func(ctx context.Context, in *messageInput) (*messageOutput, error) {
			if err := readServer(ctx, svc); err != nil {
				return nil, err
			}
			v, err := m.message(ctx, svc, in.QueueID, nil)
			return &messageOutput{Body: v}, err
		})

	huma.Register(a, reg(huma.Operation{
		OperationID: "traceMail", Method: http.MethodGet, Path: api.Prefix + "/mail/trace",
		Summary:     "Trace messages",
		Description: "Follows messages through the server's logs: where each came from, what the spam filter made of it, and what happened for each recipient, found by queue ID, Message-ID, address or domain.",
	}, api.Info{Kind: kindServer, Operation: "trace", Permission: string(api.ReadPermission(kindServer)), Risk: store.RiskRead}),
		func(ctx context.Context, in *traceInput) (*traceOutput, error) {
			if err := readServer(ctx, svc); err != nil {
				return nil, err
			}
			t, err := m.trace(ctx, svc, *in, "")
			return &traceOutput{Body: t}, err
		})

	huma.Register(a, reg(huma.Operation{
		OperationID: "traceMailDomain", Method: http.MethodGet, Path: api.Prefix + "/mail/domains/{id}/trace",
		Summary:     "Trace a domain's messages",
		Description: "The message trace, kept to messages from or to the domain's addresses.",
	}, api.Info{Kind: kindDomain, Operation: "trace", Permission: string(api.ReadPermission(kindDomain)), Risk: store.RiskRead}),
		func(ctx context.Context, in *domainTraceInput) (*traceOutput, error) {
			d, err := readableDomain(ctx, svc, in.ID)
			if err != nil {
				return nil, err
			}
			t, err := m.trace(ctx, svc, traceInput{Q: in.Q, Since: in.Since, Limit: in.Limit}, d.Spec.Name)
			return &traceOutput{Body: t}, err
		})

	huma.Register(a, reg(huma.Operation{
		OperationID: "listMailDmarcReports", Method: http.MethodGet, Path: api.Prefix + "/mail/domains/{id}/reports/dmarc",
		Summary:     "List a domain's DMARC reports",
		Description: "The DMARC reports receivers sent about the domain's mail: who sent how much, and whether it passed DKIM and SPF aligned with the domain.",
	}, api.Info{Kind: kindDomain, Operation: "dmarc_reports", Permission: string(api.ReadPermission(kindDomain)), Risk: store.RiskRead}),
		func(ctx context.Context, in *reportsInput) (*dmarcOutput, error) {
			d, err := readableDomain(ctx, svc, in.ID)
			if err != nil {
				return nil, err
			}
			list, err := m.reportStore().DMARC(ctx, reportFilter(d.Spec.Name, in.Since, in.Limit))
			if err != nil {
				return nil, err
			}
			out := &dmarcOutput{}
			out.Body.Reports = nonNil(list)
			return out, nil
		})

	huma.Register(a, reg(huma.Operation{
		OperationID: "listMailTlsReports", Method: http.MethodGet, Path: api.Prefix + "/mail/domains/{id}/reports/tls",
		Summary:     "List a domain's TLS reports",
		Description: "The TLS reports other servers sent about reaching this one for the domain: how many connections used TLS as its policy asks, and why the others failed.",
	}, api.Info{Kind: kindDomain, Operation: "tls_reports", Permission: string(api.ReadPermission(kindDomain)), Risk: store.RiskRead}),
		func(ctx context.Context, in *reportsInput) (*tlsOutput, error) {
			d, err := readableDomain(ctx, svc, in.ID)
			if err != nil {
				return nil, err
			}
			list, err := m.reportStore().TLS(ctx, reportFilter(d.Spec.Name, in.Since, in.Limit))
			if err != nil {
				return nil, err
			}
			out := &tlsOutput{}
			out.Body.Reports = nonNil(list)
			return out, nil
		})

	huma.Register(a, reg(huma.Operation{
		OperationID: "checkMailDeliverability", Method: http.MethodGet, Path: api.Prefix + "/mail/domains/{id}/deliverability",
		Summary:     "Check a domain's deliverability",
		Description: "Checks what decides whether the domain's mail lands in inboxes: its DNS records as the world sees them, reverse DNS, port 25, blocklists, DKIM, SPF, DMARC, the certificate, MTA-STS and TLS reports, each with what to do and a fix the panel can make when there is one.",
	}, api.Info{Kind: kindDomain, Operation: "deliverability", Permission: string(api.ReadPermission(kindDomain)), Risk: store.RiskRead}),
		func(ctx context.Context, in *domainInput) (*deliverabilityOutput, error) {
			d, err := readableDomain(ctx, svc, in.ID)
			if err != nil {
				return nil, err
			}
			return &deliverabilityOutput{Body: m.deliverability(ctx, svc.Store, d)}, nil
		})

	huma.Register(a, reg(huma.Operation{
		OperationID: "fixMailDeliverability", Method: http.MethodPost, Path: api.Prefix + "/mail/domains/{id}/deliverability/fix",
		Summary:     "Fix a deliverability problem",
		Description: "Makes the change a check of the deliverability checklist offered, such as turning DKIM signing on or publishing an MTA-STS policy, as one change you can preview and undo.",
		Responses:   api.ChangeSetResponses(a, "The change set that makes the fix, once it is applied"),
	}, api.Info{Kind: kindDomain, Operation: "fix", Permission: string(auth.KindPermission(kindDomain, "update")), Risk: store.RiskLow, DryRun: true, Reversible: true}),
		func(ctx context.Context, in *fixInput) (*api.ChangeSetOutput, error) {
			return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
				if !fixable(in.Body.Fix) {
					return changeset.Request{}, ErrNoFix.New("fix", in.Body.Fix, "domain", string(in.ID))
				}
				d, err := readableDomain(ctx, svc, in.ID)
				if err != nil {
					return changeset.Request{}, err
				}
				c, err := fixChange(d, in.Body.Fix)
				if err != nil {
					return changeset.Request{}, err
				}
				return changeset.Request{Title: fixTitle(in.Body.Fix, d.Spec.Name), Changes: []changeset.Change{c}}, nil
			})
		})

	huma.Register(a, reg(huma.Operation{
		OperationID: "listMailQuarantine", Method: http.MethodGet, Path: api.Prefix + "/mail/mailboxes/{id}/quarantine",
		Summary:     "List a mailbox's quarantine",
		Description: "The messages for the mailbox that the spam filter holds, to release or delete with the mailbox's actions.",
	}, api.Info{Kind: kindMailbox, Operation: "quarantine", Permission: string(api.ReadPermission(kindMailbox)), Risk: store.RiskRead}),
		func(ctx context.Context, in *mailboxInput) (*quarantineOutput, error) {
			mb, err := readableMailbox(ctx, svc, in.ID)
			if err != nil {
				return nil, err
			}
			held, err := m.quarantined(ctx, mb.Spec.Address)
			if err != nil {
				return nil, err
			}
			out := &quarantineOutput{}
			out.Body.Messages = nonNil(held)
			return out, nil
		})

	huma.Register(a, reg(huma.Operation{
		OperationID: "getMailQuarantined", Method: http.MethodGet, Path: api.Prefix + "/mail/mailboxes/{id}/quarantine/{queueId}",
		Summary:     "Read a quarantined message",
		Description: "A message the spam filter holds for the mailbox, with its headers, the start of its text and why it was held.",
	}, api.Info{Kind: kindMailbox, Operation: "quarantined", Permission: string(api.ReadPermission(kindMailbox)), Risk: store.RiskRead}),
		func(ctx context.Context, in *quarantinedInput) (*messageOutput, error) {
			mb, err := readableMailbox(ctx, svc, in.ID)
			if err != nil {
				return nil, err
			}
			v, err := m.message(ctx, svc, in.QueueID, func(q QueuedMessage) bool {
				return q.Queue == "hold" && slices.ContainsFunc(q.Recipients, func(r QueuedRecipient) bool { return strings.EqualFold(r.Address, mb.Spec.Address) })
			})
			return &messageOutput{Body: v}, err
		})

	huma.Register(a, reg(huma.Operation{
		OperationID: "openMailWebmail", Method: http.MethodPost, Path: api.Prefix + "/mail/mailboxes/{id}/webmail",
		Summary:     "Open a mailbox in webmail",
		Description: "Makes a sign-in token that opens the mailbox in webmail without its password, for as long as a webmail session lasts. Post it to the URL in the field named. The audit log records who opened it.",
	}, api.Info{Kind: kindMailbox, Operation: "webmail", Permission: string(auth.KindPermission(kindMailbox, "update")), Risk: store.RiskLow}),
		func(ctx context.Context, in *mailboxInput) (*webmailOutput, error) {
			mb, err := Mailbox.Get(ctx, svc.Store, in.ID)
			if err != nil {
				return nil, err
			}
			if err := api.AuthorizeRead(ctx, svc.Authorizer, mb.Meta); err != nil {
				return nil, err
			}
			if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(kindMailbox, "update"), auth.Target{Scope: mb.Scope, Object: mb.ID}); err != nil {
				return nil, err
			}
			s, err := m.openWebmail(ctx, svc.Store, mb)
			m.auditWebmail(ctx, mb, err)
			if err != nil {
				return nil, err
			}
			return &webmailOutput{Body: *s}, nil
		})

	huma.Register(a, reg(huma.Operation{
		OperationID: "getMailAppleProfile", Method: http.MethodGet, Path: api.Prefix + "/mail/mailboxes/{id}/profile",
		Summary:     "Download a mailbox's Apple profile",
		Description: "A configuration profile that sets the mailbox up in Mail on iPhone, iPad and Mac. The device asks for the password when it is installed.",
	}, api.Info{Kind: kindMailbox, Operation: "profile", Permission: string(api.ReadPermission(kindMailbox)), Risk: store.RiskRead}),
		func(ctx context.Context, in *mailboxInput) (*profileOutput, error) {
			mb, err := readableMailbox(ctx, svc, in.ID)
			if err != nil {
				return nil, err
			}
			_, domain, _ := mailauth.SplitAddress(mb.Spec.Address)
			srv, _ := serverOf(ctx, svc.Store)
			setup := render.ClientSetup{Domain: domain, Hostname: m.hostname(ctx, svc.Store), DisplayName: domain, POP3: srv != nil && srv.Spec.Protocols.POP3}
			body := render.MobileConfig(render.AppleProfile{
				ClientSetup: setup, Address: mb.Spec.Address, Name: mb.Spec.Name,
				Identifier: reverseDNS(domain) + ".mail." + string(mb.ID),
				UUID:       render.ProfileUUID("profile", mb.Spec.Address), AccountID: render.ProfileUUID("account", mb.Spec.Address),
			})
			name := strings.NewReplacer("@", "-at-", "/", "-").Replace(mb.Spec.Address) + ".mobileconfig"
			return &profileOutput{ContentType: "application/x-apple-aspen-config", Disposition: mime.FormatMediaType("attachment", map[string]string{"filename": name}), Body: body}, nil
		})

	huma.Register(a, reg(huma.Operation{
		OperationID: "getMailClientSetup", Method: http.MethodGet, Path: api.Prefix + "/mail/mailboxes/{id}/setup",
		Summary:     "Read how mail apps reach a mailbox",
		Description: "The servers, ports and security mail apps use to read and send the mailbox's mail, where apps find them by themselves, and where webmail and JMAP answer.",
	}, api.Info{Kind: kindMailbox, Operation: "setup", Permission: string(api.ReadPermission(kindMailbox)), Risk: store.RiskRead}),
		func(ctx context.Context, in *mailboxInput) (*clientSetupOutput, error) {
			mb, err := readableMailbox(ctx, svc, in.ID)
			if err != nil {
				return nil, err
			}
			return &clientSetupOutput{Body: m.clientSetup(ctx, svc.Store, mb)}, nil
		})

	huma.Register(a, reg(huma.Operation{
		OperationID: "getMailSieve", Method: http.MethodGet, Path: api.Prefix + "/mail/mailboxes/{id}/sieve",
		Summary:     "Read a mailbox's Sieve scripts",
		Description: "The mailbox's Sieve scripts as the server has them, the one the panel writes from its filters and automatic reply, and those mail programs added over ManageSieve, with the one that runs.",
	}, api.Info{Kind: kindMailbox, Operation: "sieve", Permission: string(api.ReadPermission(kindMailbox)), Risk: store.RiskRead}),
		func(ctx context.Context, in *mailboxInput) (*sieveOutput, error) {
			mb, err := readableMailbox(ctx, svc, in.ID)
			if err != nil {
				return nil, err
			}
			list, err := GetSieve.Call(ctx, svc.Agent, GetSieveInput{Address: mb.Spec.Address}, agent.CallOptions{Owner: mb.ID})
			if err != nil {
				return nil, err
			}
			view := SieveView{Scripts: nonNil(list.Scripts)}
			for _, s := range list.Scripts {
				if s.Active {
					got, err := GetSieve.Call(ctx, svc.Agent, GetSieveInput{Address: mb.Spec.Address, Name: s.Name}, agent.CallOptions{Owner: mb.ID})
					if err != nil {
						return nil, err
					}
					view.Active = got.Script
				}
			}
			return &sieveOutput{Body: view}, nil
		})
}

func nonNil[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

func reportFilter(domain string, since time.Time, limit int) ReportFilter {
	if since.IsZero() {
		since = time.Now().AddDate(0, 0, -30)
	}
	if limit <= 0 {
		limit = 100
	}
	return ReportFilter{Domains: []string{domain}, Since: since, Limit: limit}
}

// queue reads the queue, empty while the mail server isn't set up.
func (m *Module) queue(ctx context.Context, svc *modules.Services) (Queue, error) {
	if ok, err := exists(ctx, svc.Store, kindDomain); err != nil || !ok {
		return Queue{Messages: []QueuedMessage{}}, err
	}
	q, err := ListQueue.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if q.Messages == nil {
		q.Messages = []QueuedMessage{}
	}
	return q, err
}

// message reads a queued message, if allow takes it.
func (m *Module) message(ctx context.Context, svc *modules.Services, id string, allow func(QueuedMessage) bool) (MessageView, error) {
	q, err := m.queue(ctx, svc)
	if err != nil {
		return MessageView{}, err
	}
	i := slices.IndexFunc(q.Messages, func(msg QueuedMessage) bool { return msg.ID == id })
	if i < 0 || allow != nil && !allow(q.Messages[i]) {
		return MessageView{}, ErrNotQueued.New("id", id)
	}
	qm := q.Messages[i]
	content, err := ReadMessage.Call(ctx, svc.Agent, MessageInput{ID: id}, agent.CallOptions{})
	if err != nil {
		return MessageView{}, err
	}
	v := describeMessage(content.Message)
	v.ID, v.Queue, v.Sender, v.Arrived, v.Size = qm.ID, qm.Queue, qm.Sender, qm.Arrived, qm.Size
	for _, r := range qm.Recipients {
		v.To = append(v.To, r.Address)
	}
	return v, nil
}

// maxText bounds the text a message view shows.
const maxText = 64 << 10

// describeMessage reads what the panel shows of a message: its headers,
// decoded, and the start of its first text part.
func describeMessage(raw []byte) MessageView {
	v := MessageView{Headers: []HeaderField{}}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		v.Text = string(raw[:min(len(raw), maxText)])
		return v
	}
	dec := new(mime.WordDecoder)
	decode := func(s string) string {
		if d, err := dec.DecodeHeader(s); err == nil {
			return d
		}
		return s
	}
	for _, line := range headerOrder(raw) {
		for _, value := range msg.Header[line] {
			v.Headers = append(v.Headers, HeaderField{Name: line, Value: decode(value)})
		}
	}
	v.Subject = decode(msg.Header.Get("Subject"))
	v.From = decode(msg.Header.Get("From"))
	if s := msg.Header.Get("X-Spamd-Result"); s != "" {
		v.Spam = &SpamVerdict{Score: s}
	}
	if s := msg.Header.Get("X-Spam-Score"); s != "" {
		if v.Spam == nil {
			v.Spam = &SpamVerdict{}
		}
		v.Spam.Score = s
	}
	if s := msg.Header.Get("X-Spam-Action"); s != "" {
		if v.Spam == nil {
			v.Spam = &SpamVerdict{}
		}
		v.Spam.Action = s
	}
	if s := msg.Header.Get("X-Spam-Symbols"); s != "" && v.Spam != nil {
		v.Spam.Symbols = s
	}
	text, parts := bodyText(msg.Header.Get("Content-Type"), msg.Header.Get("Content-Transfer-Encoding"), msg.Body, 0)
	v.Text, v.Parts = text, parts
	return v
}

// headerOrder lists a message's header names in the order they come,
// each once, as net/mail keeps them canonical.
func headerOrder(raw []byte) []string {
	head, _, _ := bytes.Cut(raw, []byte("\n\n"))
	if i := bytes.Index(raw, []byte("\r\n\r\n")); i >= 0 && i < len(head) {
		head = raw[:i]
	}
	var out []string
	for _, line := range strings.Split(string(head), "\n") {
		if line == "" || line[0] == ' ' || line[0] == '\t' {
			continue
		}
		name, _, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		name = canonicalHeader(strings.TrimSpace(name))
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

func canonicalHeader(name string) string {
	return http.CanonicalHeaderKey(name)
}

// bodyText finds the first text part of a body, decoded, and names the
// attachments.
func bodyText(contentType, encoding string, body io.Reader, depth int) (string, []AttachedPart) {
	media, params, err := mime.ParseMediaType(contentType)
	if err != nil || contentType == "" {
		media = "text/plain"
	}
	if strings.HasPrefix(media, "multipart/") && depth < 5 {
		var text string
		var parts []AttachedPart
		mr := multipartReader(body, params["boundary"])
		if mr == nil {
			return "", nil
		}
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			if name := p.FileName(); name != "" {
				pt, _, _ := mime.ParseMediaType(p.Header.Get("Content-Type"))
				parts = append(parts, AttachedPart{Name: name, Type: pt})
				continue
			}
			t, sub := bodyText(p.Header.Get("Content-Type"), p.Header.Get("Content-Transfer-Encoding"), p, depth+1)
			if text == "" {
				text = t
			}
			parts = append(parts, sub...)
		}
		return text, parts
	}
	if !strings.HasPrefix(media, "text/") {
		return "", nil
	}
	data, _ := io.ReadAll(io.LimitReader(decodeTransfer(encoding, body), maxText))
	return string(data), nil
}

func multipartReader(body io.Reader, boundary string) *multipart.Reader {
	if boundary == "" {
		return nil
	}
	return multipart.NewReader(body, boundary)
}

// decodeTransfer undoes a body's transfer encoding.
func decodeTransfer(encoding string, body io.Reader) io.Reader {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, &skipSpace{r: body})
	case "quoted-printable":
		return quotedprintable.NewReader(body)
	}
	return body
}

// skipSpace drops the line breaks and spaces base64 bodies carry.
type skipSpace struct{ r io.Reader }

func (s *skipSpace) Read(p []byte) (int, error) {
	for {
		n, err := s.r.Read(p)
		k := 0
		for _, c := range p[:n] {
			if c != '\r' && c != '\n' && c != ' ' && c != '\t' {
				p[k] = c
				k++
			}
		}
		if k > 0 || err != nil {
			return k, err
		}
	}
}

// traceLimit is how many log lines one trace reads.
const traceLimit = system.MaxJournalLimit

// trace reads the logs and follows the messages in them, about a domain
// when one is given.
func (m *Module) trace(ctx context.Context, svc *modules.Services, in traceInput, domain string) (Trace, error) {
	out := Trace{Messages: []TraceMessage{}}
	if ok, err := exists(ctx, svc.Store, kindDomain); err != nil || !ok {
		out.Complete = true
		return out, err
	}
	since := in.Since
	if since.IsZero() {
		since = time.Now().Add(-24 * time.Hour)
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 100
	}
	page, err := agent.ReadJournal.Call(ctx, svc.Agent, agent.ReadJournalInput{Query: system.JournalQuery{
		Units: traceUnits, Since: since, Limit: traceLimit, Newest: true,
	}}, agent.CallOptions{})
	if err != nil {
		return out, err
	}
	out.Complete = len(page.Entries) < traceLimit
	for _, msg := range ParseTrace(page.Entries) {
		if domain != "" {
			if !msg.about(domain) {
				continue
			}
			msg = msg.within(domain)
		}
		if !msg.matches(in.Q) {
			continue
		}
		out.Messages = append(out.Messages, msg)
		if len(out.Messages) >= limit {
			break
		}
	}
	return out, nil
}
