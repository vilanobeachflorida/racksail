package hosting

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// BillingSpec connects a billing system that a billing add-on provides,
// which the hosting module then keeps informed about the accounts it
// bills.
type BillingSpec struct {
	// Provider names a provide.billing provider.
	Provider string `json:"provider" pattern:"^[a-z0-9][a-z0-9-]{0,62}$" doc:"The billing system, as the billing add-on that connects it calls it" example:"invoiceninja"`
	// Settings are the provider's own, as it describes them.
	Settings map[string]any `json:"settings,omitempty" doc:"The billing system's settings, such as its address, as its add-on describes them"`
	// Secret is a reference to a secret the provider needs, such as an
	// API key, which it gets as the secret setting.
	Secret string `json:"secret,omitempty" doc:"A secret the billing system needs, such as an API key. Send its value in the change's secrets, as secret"`
	// Events are patterns of the hosting events it is told about.
	Events []string `json:"events,omitempty" maxItems:"32" doc:"Which of the hosting module's events it is told about, as patterns such as hosting.customer.*; every one when left out" example:"[\"hosting.customer.*\",\"hosting.usage.*\"]"`
	// UsageReports sends each account's usage at the start of every month.
	UsageReports bool `json:"usageReports,omitempty" doc:"Whether every account's usage of the month before is sent at the start of each month, for billing by usage"`
	Disabled     bool `json:"disabled,omitempty" doc:"Stops telling the billing system anything until it is enabled again"`
}

// BillingStatus is how telling a billing system goes.
type BillingStatus struct {
	store.Status
	LastSent  *time.Time `json:"lastSent,omitempty" doc:"When the billing system was last told something"`
	LastError string     `json:"lastError,omitempty" doc:"Why it couldn't be told something the last time it failed; cleared once it takes a notice"`
	Sent      int64      `json:"sent,omitempty" doc:"How many notices it got"`
	// Pending are notices it couldn't be told yet, which are sent again.
	Pending int64 `json:"pending,omitempty" doc:"How many notices it couldn't be told yet, which are sent again with longer pauses in between, for up to a week"`
	Failed  int64 `json:"failed,omitempty" doc:"How many notices were given up after a week of trying"`
}

// ErrNoBillingProvider says no add-on provides the billing system.
var ErrNoBillingProvider = i18n.Define("hosting.billing_provider_missing", http.StatusUnprocessableEntity, "No billing add-on provides {provider}. Install it from the catalog first.")

// Billing is hosting.billing.
var Billing = store.Define[BillingSpec, BillingStatus](store.KindInfo{
	Name: "hosting.billing", Prefix: "bill", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeReseller},
	Title: "Billing connection", Plural: "billing-connections",
	Description: "A billing system that a billing add-on from the catalog connects, which is told what happens to the accounts it bills: " +
		"suspensions, plan changes, limits reached and, if asked, each month's usage. The server's admins connect one for every account, " +
		"and resellers for their customers. Billing systems that open and close accounts use the provisioning API, and any system can get " +
		"the hosting events through a signed webhook.",
	UI: store.UIHints{
		Icon: "receipt", TitleField: "provider",
		Columns: []store.Column{{Field: "spec.provider"}, {Field: "status.lastSent", Format: "date"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"provider": {Order: 0}, "settings": {Order: 1}, "secret": {Order: 2, Sensitive: true}, "events": {Advanced: true},
			"usageReports": {Widget: "toggle"}, "disabled": {Widget: "toggle", Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(validateBilling)

var eventPatternPattern = lazyregexp.New(`^hosting(\.[a-z*][a-z0-9_*]*){1,2}$`)

func validateBilling(ctx context.Context, obj, old *store.Object[BillingSpec, BillingStatus]) error {
	var fields []i18n.FieldError
	for i, p := range obj.Spec.Events {
		if _, err := path.Match(p, "hosting.x.y"); err != nil || !eventPatternPattern.MatchString(p) {
			fields = append(fields, i18n.Field("spec.events["+itoa(i)+"]", i18n.ErrBadValue, "reason", "use a pattern of the hosting module's events, such as hosting.customer.*"))
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// wants reports whether a connection is told about an event type.
func (s BillingSpec) wants(event string) bool {
	if s.Disabled {
		return false
	}
	if len(s.Events) == 0 {
		return true
	}
	for _, p := range s.Events {
		if ok, _ := path.Match(p, event); ok {
			return true
		}
	}
	return false
}

// openBilling connects a billing connection's provider with its settings,
// the secret's value among them as secret.
func openBilling(ctx context.Context, reg *hooks.Registry, sec secrets.Reader, b *store.Object[BillingSpec, BillingStatus]) (hooks.BillingProvider, error) {
	r, ok := reg.Provider(hooks.ProvideBilling, b.Spec.Provider)
	if !ok {
		return nil, ErrNoBillingProvider.New("provider", b.Spec.Provider)
	}
	settings := map[string]any{}
	for k, v := range b.Spec.Settings {
		settings[k] = v
	}
	if b.Spec.Secret != "" && sec != nil {
		value, err := sec.Get(ctx, secrets.Ref(b.Spec.Secret))
		if err != nil {
			return nil, err
		}
		settings["secret"] = string(value)
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	v, err := r.Provider.Open(ctx, raw)
	if err != nil {
		return nil, err
	}
	switch p := v.(type) {
	case hooks.BillingProvider:
		return p, nil
	case auth.Caller:
		return hooks.RemoteBillingProvider(p), nil
	}
	return nil, ErrNoBillingProvider.New("provider", b.Spec.Provider)
}

func itoa(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}
