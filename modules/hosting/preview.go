package hosting

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Before an email is reworded, the customer emails settings show how it
// reads: as a customer of whoever sends it gets it, in a language, with
// the words being tried or those it has now, filled in with made-up values
// or a customer's own. Nothing is sent and nothing changes.

// EmailPreviewInput is an email to show.
type EmailPreviewInput struct {
	Template string `json:"template" enum:"welcome,usage_warning,usage_exceeded,suspended,unsuspended,terminated,reinstated,throttled,unthrottled,notice" doc:"Which email"`
	Locale   string `json:"locale,omitempty" doc:"The language to show it in, such as de or pt-BR; English when left out" example:"de"`
	Owner    string `json:"owner,omitempty" doc:"Whose customers get it: server, the default, or reseller:<id>" example:"server"`
	// Subject and Body try words before they are kept.
	Subject string `json:"subject,omitempty" maxLength:"200" doc:"A subject to try instead of the one the email has now, with its variables in braces"`
	Body    string `json:"body,omitempty" maxLength:"20000" doc:"A text to try instead of the one the email has now, with its variables in braces"`
	// Customer shows the email as one customer would get it.
	Customer store.ID `json:"customer,omitempty" doc:"A customer to show it as they would get it, in their language and from whoever sells them hosting; made-up values when left out"`
}

// EmailPreview is how an email reads.
type EmailPreview struct {
	Subject string `json:"subject" doc:"The email's subject"`
	Text    string `json:"text" doc:"The email as plain text: the greeting, its words, where to get help and the signature"`
	// HTML is what mail programs show.
	HTML  string     `json:"html,omitempty" doc:"The email dressed in the theme of whoever sends it, as mail programs show it"`
	Words EmailWords `json:"words" doc:"The words the email has now for these customers in this language, with its variables in braces, which rewording starts from"`
}

// EmailWords are an email's words as written.
type EmailWords struct {
	Subject string `json:"subject" doc:"The subject"`
	Body    string `json:"body" doc:"The text, between the greeting and where to get help"`
	// Own says the words are the owner's, rather than Racksail's.
	Own bool `json:"own" doc:"Whether these are the owner's own words rather than Racksail's"`
}

type previewInput struct {
	Body EmailPreviewInput
}

type previewOutput struct {
	Body EmailPreview
}

// registerPreview adds the operation that shows how an email reads.
func (m *Module) registerPreview(a huma.API) {
	op := huma.Operation{
		OperationID: "previewHostingEmail", Method: http.MethodPost, Path: api.Prefix + "/hosting/emails/preview", Tags: []string{tag}, Security: api.Protected,
		Summary: "Show how a customer email reads",
		Description: "Shows one of the customer emails as a customer of the server or of a reseller gets it, in a language: with the words given to try, " +
			"or those it has now, filled in with made-up values or a customer's own, as text and dressed in the theme. It sends nothing and changes nothing.",
	}
	api.Describe(&op, api.Info{Kind: EmailTemplate.Name(), Operation: "preview", Permission: "hosting.email_template.read", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *previewInput) (*previewOutput, error) {
		out, err := m.preview(ctx, in.Body)
		if err != nil {
			return nil, err
		}
		return &previewOutput{Body: out}, nil
	})
}

// preview renders an email as its customers would get it.
func (m *Module) preview(ctx context.Context, in EmailPreviewInput) (EmailPreview, error) {
	svc := m.services()
	vars, ok := EmailVars[in.Template]
	if !ok {
		return EmailPreview{}, i18n.Invalid(i18n.Field("body.template", i18n.ErrBadValue, "reason", "name one of the customer emails, such as welcome"))
	}
	if in.Locale != "" && !localePattern.MatchString(in.Locale) {
		return EmailPreview{}, i18n.Invalid(i18n.Field("body.locale", i18n.ErrBadValue, "reason", "use a language tag such as en, de or pt-BR"))
	}
	var fields []i18n.FieldError
	for _, f := range []struct{ path, text string }{{"body.subject", in.Subject}, {"body.body", in.Body}} {
		if err := checkPlaceholders(f.text, vars); err != nil {
			var v *unknownVar
			if errors.As(err, &v) {
				fields = append(fields, i18n.Field(f.path, ErrTemplateVar, "template", in.Template, "variable", v.name, "variables", strings.Join(vars, ", ")))
				continue
			}
			fields = append(fields, i18n.Field(f.path, i18n.ErrBadValue, "reason", err.Error()))
		}
	}
	if len(fields) > 0 {
		return EmailPreview{}, i18n.Invalid(fields...)
	}

	var c *addressee
	if in.Customer != "" {
		sub, err := Customer.Get(ctx, svc.Store, in.Customer)
		if err != nil {
			return EmailPreview{}, err
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, sub.Meta); err != nil {
			return EmailPreview{}, err
		}
		if c, err = m.addresseeOf(ctx, svc.Store, sub); err != nil {
			return EmailPreview{}, err
		}
	} else {
		owner := store.ServerScope()
		if in.Owner != "" {
			s, err := store.ParseScope(in.Owner)
			if err != nil || (s.Level != store.ScopeServer && s.Level != store.ScopeReseller) {
				return EmailPreview{}, i18n.Invalid(i18n.Field("body.owner", i18n.ErrBadValue, "reason", "use server or reseller:<id>"))
			}
			owner = s
		}
		if err := api.Authorize(ctx, svc.Authorizer, "hosting.email_template.read", auth.Target{Scope: owner}); err != nil {
			return EmailPreview{}, err
		}
		var err error
		if c, err = m.presenting(ctx, svc.Store, owner); err != nil {
			return EmailPreview{}, err
		}
		c.name = words(in.Locale, "hosting.preview.name", nil)
		c.account = &store.Object[account.AccountSpec, account.AccountStatus]{Spec: account.AccountSpec{Name: words(in.Locale, "hosting.preview.account", nil)}}
	}
	if in.Locale != "" {
		c.locale = in.Locale
	}

	var try *EmailTemplateSpec
	if in.Subject != "" || in.Body != "" {
		subject, body, _, err := m.currentWords(ctx, svc.Store, c.seller, in.Template, c.locale)
		if err != nil {
			return EmailPreview{}, err
		}
		try = &EmailTemplateSpec{Template: in.Template, Locale: in.Locale, Subject: cmp.Or(in.Subject, subject), Body: cmp.Or(in.Body, body)}
	}
	text, err := m.renderWith(ctx, svc.Store, c, in.Template, m.sampleVars(ctx, c, in.Template), try)
	if err != nil {
		return EmailPreview{}, err
	}
	out := EmailPreview{Subject: text.Subject, Text: text.Body}
	out.Words.Subject, out.Words.Body, out.Words.Own, err = m.currentWords(ctx, svc.Store, c.seller, in.Template, c.locale)
	if err != nil {
		return EmailPreview{}, err
	}
	if svc.Notify != nil {
		msg := notify.Message{
			Title: text.Subject, Body: text.Body, Severity: events.SeverityInfo, Locale: c.locale,
			Theme: c.seller.String(), Brand: c.brand, ReplyTo: c.replyTo,
		}
		if c.panelURL != "" {
			msg.URL, msg.ActionLabel = c.panelURL, words(c.locale, "hosting.email.action.panel", nil)
		}
		if out.HTML, err = notify.HTML(ctx, msg, svc.Notify.Env()); err != nil {
			return EmailPreview{}, err
		}
	}
	return out, nil
}

// sampleVars are made-up values for the variables of an email, as a
// customer might get it.
func (m *Module) sampleVars(ctx context.Context, c *addressee, template string) map[string]any {
	disk := meterWords(MeterDisk, diskMeter.Title)
	switch template {
	case TemplateWelcome:
		plan := wordsOf("hosting.preview.plan", nil)
		if c.sub != nil {
			if p, err := Plan.Get(ctx, m.services().Store, c.sub.Spec.Plan); err == nil {
				return map[string]any{"plan": p.Spec.Name}
			}
		}
		return map[string]any{"plan": plan}
	case TemplateUsageWarning:
		return map[string]any{"what": disk, "used": formatBytes(9 << 29), "limit": formatBytes(5 << 30), "percent": 90}
	case TemplateUsageExceeded:
		return map[string]any{"what": disk, "used": formatBytes(11 << 29), "limit": formatBytes(5 << 30), "action": wordsOf("hosting.overlimit.throttle", nil)}
	case TemplateSuspended:
		return map[string]any{"reason": wordsOf("hosting.reason.billing", nil), "message": ""}
	case TemplateTerminated:
		return map[string]any{"removeAt": retentionEnd(time.Now().UTC(), m.settings(ctx).retentionDays())}
	case TemplateThrottled:
		return map[string]any{"reason": localized(func(locale string) string {
			return words(locale, "hosting.throttle.over_limit", map[string]any{"what": disk(locale)})
		})}
	case TemplateNotice:
		return map[string]any{"subject": wordsOf("hosting.preview.notice.subject", nil), "body": wordsOf("hosting.preview.notice.body", nil)}
	}
	return map[string]any{}
}
