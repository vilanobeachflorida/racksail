package hosting

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// NoticeSpec is a notice to customers, such as an incident or planned
// maintenance, sent by email when its send action is taken.
type NoticeSpec struct {
	Subject string `json:"subject" minLength:"1" maxLength:"200" doc:"The email's subject" example:"Planned maintenance on Sunday night"`
	Body    string `json:"body" minLength:"1" maxLength:"20000" doc:"What customers are told, in plain text"`
	// Severity says how urgent it is, which the email shows.
	Severity events.Severity `json:"severity,omitempty" enum:"info,notice,warning,error,critical" doc:"How urgent it is: info, notice, warning, error or critical; notice when left out"`
	Audience Audience        `json:"audience,omitzero" doc:"Which customers get it; every customer of whoever sends it when left out"`
}

// Audience is which customers a notice goes to.
type Audience struct {
	// Plans narrows it to the accounts on these plans.
	Plans []store.ID `json:"plans,omitempty" maxItems:"100" doc:"Only the accounts on these plans"`
	// Accounts narrows it to these accounts.
	Accounts []store.ID `json:"accounts,omitempty" maxItems:"1000" doc:"Only these accounts"`
	// Suspended includes suspended and terminated accounts.
	Suspended bool `json:"suspended,omitempty" doc:"Whether suspended and terminated accounts get it too"`
}

// NoticeStatus is what came of a notice.
type NoticeStatus struct {
	store.Status
	SentAt     *time.Time `json:"sentAt,omitempty" doc:"When it was last sent"`
	Recipients int        `json:"recipients,omitempty" doc:"How many addresses it was sent to"`
	Accounts   int        `json:"accounts,omitempty" doc:"How many accounts it went to"`
	// Skipped are accounts nobody could be written to.
	Skipped int `json:"skipped,omitempty" doc:"How many accounts had nobody to write to"`
}

// ActionSendNotice sends a notice.
const ActionSendNotice = "send"

// SendNoticeOutput is what sending a notice did.
type SendNoticeOutput struct {
	Accounts   int `json:"accounts" doc:"How many accounts it went to"`
	Recipients int `json:"recipients" doc:"How many addresses it was sent to"`
	Skipped    int `json:"skipped" doc:"How many accounts had nobody to write to"`
}

// ErrNoticeEmpty refuses a notice that would reach nobody.
var ErrNoticeEmpty = i18n.Define("hosting.notice_reaches_nobody", http.StatusUnprocessableEntity, "No account of yours matches who the notice is for, so nobody would get it.")

// Notice is hosting.notice.
var Notice = store.Define[NoticeSpec, NoticeStatus](store.KindInfo{
	Name: "hosting.notice", Prefix: "ntc", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeReseller},
	Title: "Customer notice", Plural: "notices",
	Description: "A notice to customers, such as an incident or planned maintenance, which its send action emails to every account it is for: " +
		"all the customers of the server or of a reseller, or those on some plans or some accounts. Each customer gets it signed with the brand of their reseller or the server.",
	Actions: []store.Action{{
		Name: ActionSendNotice, Title: "Send", Summary: "Email the notice to the customers it is for",
		Description: "Sends the notice by email to the contact, or else the people, of every account it is for. Sending again sends it again.",
		Risk:        store.RiskMedium, Past: "sent", Output: SendNoticeOutput{},
	}},
	UI: store.UIHints{
		Icon: "megaphone", TitleField: "subject", SubtitleField: "severity",
		Columns: []store.Column{{Field: "spec.severity", Format: "badge"}, {Field: "status.sentAt", Format: "date"}, {Field: "status.recipients"}},
		Fields: map[string]store.FieldHint{
			"subject": {Order: 0}, "body": {Order: 1, Widget: "textarea"}, "severity": {Order: 2}, "audience": {Order: 3},
			// Plans and accounts are chosen from those there are, not typed as IDs.
			"audience.plans":    {Widget: "resource", Kind: Plan.Name()},
			"audience.accounts": {Widget: "resource", Kind: "core.account"},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(validateNotice)

func validateNotice(ctx context.Context, obj, old *store.Object[NoticeSpec, NoticeStatus]) error {
	s := obj.Spec
	if s.Severity != "" && !s.Severity.Valid() {
		return i18n.Invalid(i18n.Field("spec.severity", i18n.ErrBadValue, "reason", "use info, notice, warning, error or critical"))
	}
	var fields []i18n.FieldError
	for i, id := range s.Audience.Plans {
		if !id.Valid() || slices.Index(s.Audience.Plans, id) != i {
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.audience.plans[%d]", i), i18n.ErrBadValue, "reason", "name each plan once, by its ID"))
		}
	}
	for i, id := range s.Audience.Accounts {
		if !id.Valid() || slices.Index(s.Audience.Accounts, id) != i {
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.audience.accounts[%d]", i), i18n.ErrBadValue, "reason", "name each account once, by its ID"))
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// severity is how urgent a notice is.
func (s NoticeSpec) severity() events.Severity {
	if s.Severity == "" {
		return events.SeverityNotice
	}
	return s.Severity
}

// audience lists the customers a notice goes to: the customers of
// whoever owns it, narrowed as its audience says.
func noticeAudience(ctx context.Context, rd store.Reader, n *store.Object[NoticeSpec, NoticeStatus]) ([]*store.Object[CustomerSpec, CustomerStatus], error) {
	var subs []*store.Object[CustomerSpec, CustomerStatus]
	if n.Scope.Level == store.ScopeReseller {
		list, err := resellerCustomers(ctx, rd, n.Scope.ID)
		if err != nil {
			return nil, err
		}
		subs = list
	} else {
		list, err := allCustomers(ctx, rd)
		if err != nil {
			return nil, err
		}
		subs = list
	}
	a := n.Spec.Audience
	var out []*store.Object[CustomerSpec, CustomerStatus]
	for _, sub := range subs {
		switch {
		case len(a.Plans) > 0 && !slices.Contains(a.Plans, sub.Spec.Plan):
		case len(a.Accounts) > 0 && !slices.Contains(a.Accounts, sub.Scope.ID):
		case !a.Suspended && sub.Spec.effectiveState() != StateActive:
		default:
			out = append(out, sub)
		}
	}
	return out, nil
}

// allCustomers lists every customer, leaving out those being
// deleted.
func allCustomers(ctx context.Context, rd store.Reader) ([]*store.Object[CustomerSpec, CustomerStatus], error) {
	all, err := listAll(ctx, rd, store.Query{Kind: Customer.Name()})
	if err != nil {
		return nil, err
	}
	out := make([]*store.Object[CustomerSpec, CustomerStatus], 0, len(all))
	for _, r := range all {
		obj, err := Customer.Decode(r)
		if err != nil {
			return nil, err
		}
		out = append(out, obj)
	}
	return out, nil
}
