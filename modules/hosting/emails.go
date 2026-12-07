package hosting

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// The words of customer emails and suspension pages are ICU messages like
// the UI's: messages/en.json holds them in English, and a translation is
// messages/<locale>.json with the same keys.
//
//go:embed messages/*.json
var messageFiles embed.FS

var (
	messagesOnce sync.Once
	messages     *i18n.Catalog
	messagesErr  error
	// raw are the catalog's messages as written, by locale.
	raw map[i18n.Locale]map[string]string
)

var localeFile = lazyregexp.New(`^([a-z]{2,3}(-[A-Za-z0-9]{2,8})*)\.json$`)

// Messages returns the catalog of customer emails and pages, in every
// language there is a translation for.
func Messages() (*i18n.Catalog, error) {
	messagesOnce.Do(func() { messages, raw, messagesErr = loadMessages(messageFiles) })
	return messages, messagesErr
}

// rawWords is a message of the catalog as written, with its variables in
// braces, in a locale, its base language or English.
func rawWords(locale, key string) string {
	if _, err := Messages(); err != nil && raw == nil {
		return ""
	}
	l := i18n.Locale(locale)
	for _, try := range []i18n.Locale{l, l.Base(), i18n.English} {
		if msg, ok := raw[try][key]; ok {
			return msg
		}
	}
	return ""
}

// loadMessages reads the catalogs. A translation may only hold keys the
// English catalog has.
func loadMessages(files fs.FS) (*i18n.Catalog, map[i18n.Locale]map[string]string, error) {
	c := i18n.NewCatalog()
	byLocale := map[i18n.Locale]map[string]string{}
	read := func(name string) (map[string]string, error) {
		data, err := fs.ReadFile(files, path.Join("messages", name))
		if err != nil {
			return nil, err
		}
		var m map[string]string
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, fmt.Errorf("hosting: messages/%s: %w", name, err)
		}
		return m, nil
	}
	english, err := read("en.json")
	if err != nil {
		return c, byLocale, err
	}
	c.Add(i18n.English, english)
	byLocale[i18n.English] = english
	entries, err := fs.ReadDir(files, "messages")
	if err != nil {
		return c, byLocale, err
	}
	var errs []string
	for _, e := range entries {
		m := localeFile.FindStringSubmatch(e.Name())
		if m == nil {
			errs = append(errs, "messages/"+e.Name()+" isn't named after a locale")
			continue
		}
		if m[1] == string(i18n.English) {
			continue
		}
		translated, err := read(e.Name())
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		for key := range translated {
			if _, ok := english[key]; !ok {
				errs = append(errs, fmt.Sprintf("messages/%s has %s, which English doesn't", e.Name(), key))
			}
		}
		c.Add(i18n.Locale(m[1]), translated)
		byLocale[i18n.Locale(m[1])] = translated
	}
	if len(errs) > 0 {
		return c, byLocale, fmt.Errorf("hosting: %s", strings.Join(errs, "; "))
	}
	return c, byLocale, nil
}

// localized is a variable of an email whose words depend on the email's
// language, which is known once its recipients are.
type localized func(locale string) string

// wordsOf is a localized message of the catalog.
func wordsOf(key string, params map[string]any) localized {
	return func(locale string) string { return words(locale, key, params) }
}

// meterWords names a meter inside a sentence of an email: in the
// catalog's words for the meters it knows, and as the meter's module
// calls it otherwise.
func meterWords(meter, title string) localized {
	return func(locale string) string {
		key := "hosting.meter." + meter
		if w := words(locale, key, nil); w != key {
			return w
		}
		return title
	}
}

// words is a message of the catalog in a locale, English when it has no
// translation.
func words(locale, key string, params map[string]any) string {
	c, _ := Messages()
	if c == nil {
		return key
	}
	return c.Message(i18n.Locale(locale), key, params)
}

// Customer emails, which hosting.email_template resources can reword.
const (
	TemplateWelcome       = "welcome"
	TemplateUsageWarning  = "usage_warning"
	TemplateUsageExceeded = "usage_exceeded"
	TemplateSuspended     = "suspended"
	TemplateUnsuspended   = "unsuspended"
	TemplateTerminated    = "terminated"
	TemplateReinstated    = "reinstated"
	TemplateThrottled     = "throttled"
	TemplateUnthrottled   = "unthrottled"
	TemplateNotice        = "notice"
	templateMessage       = "message"
)

// EmailVars are the variables each customer email can use, in {name}
// placeholders.
var EmailVars = map[string][]string{
	TemplateWelcome:       {"name", "account", "plan", "panelUrl", "brand", "support"},
	TemplateUsageWarning:  {"name", "account", "what", "used", "limit", "percent", "brand", "support", "panelUrl"},
	TemplateUsageExceeded: {"name", "account", "what", "used", "limit", "action", "brand", "support", "panelUrl"},
	TemplateSuspended:     {"name", "account", "reason", "message", "brand", "support"},
	TemplateUnsuspended:   {"name", "account", "brand", "support", "panelUrl"},
	TemplateTerminated:    {"name", "account", "removeAt", "brand", "support"},
	TemplateReinstated:    {"name", "account", "brand", "support", "panelUrl"},
	TemplateThrottled:     {"name", "account", "reason", "brand", "support"},
	TemplateUnthrottled:   {"name", "account", "brand", "support"},
	TemplateNotice:        {"name", "account", "subject", "body", "brand", "support"},
}

// EmailTemplateSpec rewords one customer email for the customers of
// whoever owns it: the server's, or a reseller's.
type EmailTemplateSpec struct {
	Template string `json:"template" enum:"welcome,usage_warning,usage_exceeded,suspended,unsuspended,terminated,reinstated,throttled,unthrottled,notice" doc:"Which email it rewords"`
	// Locale is the language it is for; one without a locale is used for
	// every language without a template of its own.
	Locale string `json:"locale,omitempty" doc:"The language it is for, such as de or pt-BR; every language without a template of its own when left out" example:"de"`
	// Subject and Body are ICU messages with the email's variables, such
	// as {account} or {plan}.
	Subject string `json:"subject" minLength:"1" maxLength:"200" doc:"The subject, with the email's variables in braces, such as {account}" example:"Welcome to {brand}, {name}"`
	Body    string `json:"body" minLength:"1" maxLength:"20000" doc:"The text, with the email's variables in braces; the greeting, the line on where to get help and the signature go around it"`
}

// EmailTemplateStatus is what the panel last saw of an email template.
type EmailTemplateStatus struct {
	store.Status
}

// Errors of email templates.
var (
	ErrTemplateTaken = i18n.Define("hosting.email_template_taken", http.StatusConflict, "There is already a {template} email for {locale} here. Change that one instead.")
	ErrTemplateVar   = i18n.Define("hosting.email_template_variable", http.StatusUnprocessableEntity, "The {template} email has no variable {variable}; it has {variables}.")
)

// EmailTemplate is hosting.email_template.
var EmailTemplate = store.Define[EmailTemplateSpec, EmailTemplateStatus](store.KindInfo{
	Name: "hosting.email_template", Prefix: "etpl", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeReseller},
	Title: "Customer email", Plural: "email-templates",
	Description: "Your own words for one of the emails customers get: welcome, a limit near or reached, suspended, unsuspended, terminated, reinstated, " +
		"slowed down and back to full speed, and notices. The server's admins reword them for the server's customers, and resellers for theirs; " +
		"without one, customers get Racksail's words in their language. Emails are signed with the brand of the customer's reseller or the server.",
	Indexes: []store.Index{{Name: "template", Path: "template"}},
	UI: store.UIHints{
		Icon: "mail", TitleField: "template", SubtitleField: "locale",
		Columns: []store.Column{{Field: "spec.template", Format: "badge"}, {Field: "spec.locale"}, {Field: "spec.subject"}},
		Fields: map[string]store.FieldHint{
			"template": {Order: 0, CreateOnly: true}, "locale": {Order: 1, CreateOnly: true},
			"subject": {Order: 2}, "body": {Order: 3, Widget: "textarea"},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
})

func init() {
	// The validator reads the kind's other resources, so it is set once both
	// exist.
	EmailTemplate.WithValidator(validateEmailTemplate)
}

func validateEmailTemplate(ctx context.Context, obj, old *store.Object[EmailTemplateSpec, EmailTemplateStatus]) error {
	s := obj.Spec
	vars, ok := EmailVars[s.Template]
	if !ok {
		return i18n.Invalid(i18n.Field("spec.template", i18n.ErrBadValue, "reason", "name one of the customer emails, such as welcome"))
	}
	if s.Locale != "" && !localePattern.MatchString(s.Locale) {
		return i18n.Invalid(i18n.Field("spec.locale", i18n.ErrBadValue, "reason", "use a language tag such as en, de or pt-BR"))
	}
	if old != nil && (old.Spec.Template != s.Template || old.Spec.Locale != s.Locale) {
		return i18n.Invalid(i18n.Field("spec.template", i18n.ErrImmutable))
	}
	var fields []i18n.FieldError
	for _, f := range []struct{ path, text string }{{"spec.subject", s.Subject}, {"spec.body", s.Body}} {
		if err := checkPlaceholders(f.text, vars); err != nil {
			var v *unknownVar
			if errors.As(err, &v) {
				fields = append(fields, i18n.Field(f.path, ErrTemplateVar, "template", s.Template, "variable", v.name, "variables", strings.Join(vars, ", ")))
				continue
			}
			fields = append(fields, i18n.Field(f.path, i18n.ErrBadValue, "reason", err.Error()))
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	if old != nil {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	scope := obj.Scope
	list, _, err := EmailTemplate.List(ctx, rd, store.Query{Scope: &scope, Index: map[string]string{"template": s.Template}, Limit: store.MaxLimit})
	if err != nil {
		return err
	}
	for _, t := range list {
		if t.ID != obj.ID && !t.Deleted() && t.Spec.Locale == s.Locale {
			locale := s.Locale
			if locale == "" {
				locale = "every language"
			}
			return ErrTemplateTaken.New("template", s.Template, "locale", locale)
		}
	}
	return nil
}

type unknownVar struct{ name string }

func (u *unknownVar) Error() string { return "unknown variable " + u.name }

// checkPlaceholders makes sure a message's braces close and its
// placeholders name variables it has, such as {account} or
// {count, plural, one {# day} other {# days}}.
func checkPlaceholders(msg string, vars []string) error {
	depth, start := 0, 0
	for i := 0; i < len(msg); i++ {
		switch msg[i] {
		case '{':
			if depth == 0 {
				start = i
			}
			depth++
		case '}':
			if depth == 0 {
				return errors.New("a } closes no brace")
			}
			depth--
			if depth > 0 {
				continue
			}
			inner := msg[start+1 : i]
			name, _, _ := strings.Cut(inner, ",")
			name = strings.TrimSpace(name)
			if name == "" {
				return errors.New("braces hold a variable's name, such as {account}")
			}
			if !slices.Contains(vars, name) {
				return &unknownVar{name}
			}
		}
	}
	if depth != 0 {
		return errors.New("a { is never closed")
	}
	return nil
}

// emailText is a customer email in a language: its subject, and its text
// with the greeting, where to get help and the signature around it.
type emailText struct {
	Subject string
	Body    string
}

// addressee is who a customer email is for and what it says of them.
type addressee struct {
	account  *store.Object[account.AccountSpec, account.AccountStatus]
	sub      *store.Object[CustomerSpec, CustomerStatus]
	seller   store.Scope
	brand    string
	support  string
	panelURL string
	locale   string
	name     string
	// replyTo is where the customer's replies go: the seller's support
	// address, when it has one.
	replyTo string
}

// addresseeOf works out who an account's emails are for, as its reseller or
// the server presents itself.
func (m *Module) addresseeOf(ctx context.Context, rd store.Reader, sub *store.Object[CustomerSpec, CustomerStatus]) (*addressee, error) {
	acct, err := account.Kind.Get(ctx, rd, sub.Scope.ID)
	if err != nil {
		return nil, err
	}
	seller := store.ServerScope()
	if r := acct.Spec.Reseller; r != "" {
		seller = store.ResellerScope(r)
	}
	c, err := m.presenting(ctx, rd, seller)
	if err != nil {
		return nil, err
	}
	c.account, c.sub, c.locale, c.name = acct, sub, sub.Spec.Contact.Locale, sub.Spec.Contact.Name
	if c.name == "" {
		c.name = acct.Spec.Name
	}
	return c, nil
}

// presenting is how a seller presents itself to its customers: its brand,
// where to get help, where replies go and where its customers sign in. A
// reseller's customers hear from the reseller alone, so they are sent to
// the panel under the reseller's host name, and, while the reseller has
// none, told of the panel without an address rather than given the
// server's.
func (m *Module) presenting(ctx context.Context, rd store.Reader, seller store.Scope) (*addressee, error) {
	c := &addressee{seller: seller}
	settings := m.settings(ctx)
	if seller.Level == store.ScopeServer {
		c.support, c.panelURL = settings.support(), m.panelURL()
		if validEmail(settings.SupportEmail) {
			c.replyTo = settings.SupportEmail
		}
	} else {
		res, err := Reseller.Get(ctx, rd, seller.ID)
		switch {
		case err == nil:
			c.brand = res.Spec.Name
			c.support = res.Spec.Branding.supportLine()
			if validEmail(res.Spec.Branding.SupportEmail) {
				c.replyTo = res.Spec.Branding.SupportEmail
			}
			c.panelURL = res.Spec.Branding.panelURL()
		case !store.ErrNotFound.Is(err):
			return nil, err
		}
	}
	if t, err := themes.Of(ctx, rd, seller); err == nil && t != nil && t.Spec.BrandName != "" {
		c.brand = t.Spec.BrandName
	} else if seller.Level == store.ScopeServer {
		if c.brand = settings.BrandName; c.brand == "" {
			c.brand = "Racksail"
		}
	}
	return c, nil
}

// render writes a customer email in the customer's language: the seller's
// own words for it when it has some, and Racksail's otherwise. A
// reseller's customers never get the server's words, which may name the
// server's brand.
func (m *Module) render(ctx context.Context, rd store.Reader, c *addressee, template string, vars map[string]any) (emailText, error) {
	return m.renderWith(ctx, rd, c, template, vars, nil)
}

// renderWith is render with words to try in place of the email's own,
// unless try is nil.
func (m *Module) renderWith(ctx context.Context, rd store.Reader, c *addressee, template string, vars map[string]any, try *EmailTemplateSpec) (emailText, error) {
	panel := c.panelURL
	if panel == "" {
		// A panel without a name people can reach is still where they sign
		// in; the email says so in words rather than leave a gap.
		panel = words(c.locale, "hosting.email.panel.unknown", map[string]any{"brand": c.brand})
	}
	params := map[string]any{"name": c.name, "account": c.account.Spec.Name, "brand": c.brand, "support": c.support, "panelUrl": panel}
	for k, v := range vars {
		if words, ok := v.(localized); ok {
			v = words(c.locale)
		}
		params[k] = v
	}
	subject := words(c.locale, "hosting.email."+template+".subject", params)
	body := words(c.locale, "hosting.email."+template+".body", params)
	if template != templateMessage {
		own := try
		if own == nil {
			var err error
			if own, err = m.ownWords(ctx, rd, c.seller, template, c.locale); err != nil {
				return emailText{}, err
			}
		}
		if own != nil {
			locale := i18n.Locale(c.locale)
			if locale == "" {
				locale = i18n.English
			}
			subject = i18n.FormatIn(locale, own.Subject, params)
			body = i18n.FormatIn(locale, own.Body, params)
		}
	}
	parts := []string{words(c.locale, "hosting.email.greeting", params), strings.TrimSpace(body)}
	if c.support != "" {
		parts = append(parts, words(c.locale, "hosting.email.support", params))
	}
	parts = append(parts, words(c.locale, "hosting.email.signature", params))
	return emailText{Subject: strings.TrimSpace(subject), Body: strings.Join(parts, "\n\n")}, nil
}

// ownWords finds the template a seller wrote for an email in a language:
// its own for the language, for the language's base, or for every
// language. A reseller's customers never get the server's own words, which
// may name the server's brand, but Racksail's in their language.
func (m *Module) ownWords(ctx context.Context, rd store.Reader, seller store.Scope, template, locale string) (*EmailTemplateSpec, error) {
	locales := []string{locale}
	if base := string(i18n.Locale(locale).Base()); base != locale {
		locales = append(locales, base)
	}
	locales = append(locales, "")
	list, _, err := EmailTemplate.List(ctx, rd, store.Query{Scope: &seller, Index: map[string]string{"template": template}, Limit: store.MaxLimit})
	if err != nil {
		return nil, err
	}
	for _, l := range locales {
		for _, t := range list {
			if !t.Deleted() && t.Scope == seller && t.Spec.Locale == l {
				spec := t.Spec
				return &spec, nil
			}
		}
	}
	return nil, nil
}

// currentWords are the words an email has now for a seller's customers in
// a language, as written, with its variables in braces: the seller's own,
// or Racksail's.
func (m *Module) currentWords(ctx context.Context, rd store.Reader, seller store.Scope, template, locale string) (subject, body string, own bool, err error) {
	t, err := m.ownWords(ctx, rd, seller, template, locale)
	if err != nil {
		return "", "", false, err
	}
	if t != nil {
		return t.Subject, t.Body, true, nil
	}
	return rawWords(locale, "hosting.email."+template+".subject"), rawWords(locale, "hosting.email."+template+".body"), false, nil
}

// recipients are who an account's emails go to: its contact, or its own
// people with an email address.
func (m *Module) recipients(ctx context.Context, c *addressee) ([]string, error) {
	if e := c.sub.Spec.Contact.Email; e != "" {
		return []string{e}, nil
	}
	svc := m.services()
	if svc == nil || svc.Identity == nil {
		return nil, nil
	}
	members, err := svc.Identity.Members(ctx, c.account.ID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, u := range members {
		if u.Disabled || u.Email == "" || !ownsAccount(u.Grants, c.account.ID) {
			continue
		}
		if c.locale == "" && u.Locale != "" {
			c.locale = u.Locale
		}
		if !slices.Contains(out, u.Email) {
			out = append(out, u.Email)
		}
	}
	sort.Strings(out)
	return out, nil
}

// ownsAccount reports whether grants are a person's of the account itself,
// rather than a reseller's or an admin's.
func ownsAccount(grants []auth.Grant, acct store.ID) bool {
	return slices.ContainsFunc(grants, func(g auth.Grant) bool {
		return g.Scope == store.AccountScope(acct) && g.Object == "" && (g.Role == auth.RoleOwner || g.Role == auth.RoleCollaborator)
	})
}

// sendEmail sends one of an account's customer emails to everyone it goes
// to, and returns their addresses. id makes each delivery the same on every
// attempt.
func (m *Module) sendEmail(ctx context.Context, rd store.Reader, sub *store.Object[CustomerSpec, CustomerStatus], template string, vars map[string]any, severity events.Severity, id string) ([]string, error) {
	svc := m.services()
	if svc == nil || svc.Notify == nil {
		return nil, errNoNotify
	}
	c, err := m.addresseeOf(ctx, rd, sub)
	if err != nil {
		return nil, err
	}
	to, err := m.recipients(ctx, c)
	if err != nil {
		return nil, err
	}
	if len(to) == 0 {
		return nil, ErrNoRecipients.New()
	}
	text, err := m.render(ctx, rd, c, template, vars)
	if err != nil {
		return nil, err
	}
	// The email wears the seller's theme and name, and replies go to the
	// seller.
	msg := notify.Message{
		ID: id, Title: text.Subject, Body: text.Body, Severity: severity, Locale: c.locale,
		Theme: c.seller.String(), Brand: c.brand, ReplyTo: c.replyTo,
	}
	if c.panelURL != "" {
		msg.URL, msg.ActionLabel = c.panelURL, words(c.locale, "hosting.email.action.panel", nil)
	}
	var errs []error
	for _, addr := range to {
		if _, err := svc.Notify.Send(ctx, notify.Recipient{Email: addr}, msg); err != nil {
			errs = append(errs, fmt.Errorf("writing to %s: %w", addr, err))
		}
	}
	return to, errors.Join(errs...)
}

var errNoNotify = errors.New("hosting: the panel has no notifications to send customer emails with")
