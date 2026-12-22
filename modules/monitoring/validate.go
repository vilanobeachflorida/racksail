package monitoring

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// invalid turns field errors into a validation error, or nil without any.
func invalid(fields []i18n.FieldError) error {
	if len(fields) == 0 {
		return nil
	}
	return i18n.Invalid(fields...)
}

func badField(path, reason string) i18n.FieldError {
	return i18n.Field(path, i18n.ErrBadValue, "reason", reason)
}

// parseNetwork reads an address or a network, as settings write them.
func parseNetwork(s string) (netip.Prefix, bool) {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), true
	}
	if a, err := netip.ParseAddr(s); err == nil {
		a = a.Unmap()
		return netip.PrefixFrom(a, a.BitLen()), true
	}
	return netip.Prefix{}, false
}

func validateSettings(ctx context.Context, obj, old *store.Object[SettingsSpec, SettingsStatus]) error {
	var fields []i18n.FieldError
	s := obj.Spec
	for i, n := range s.Analytics.Ignore {
		if _, ok := parseNetwork(n); !ok {
			fields = append(fields, badField(fmt.Sprintf("spec.analytics.ignore[%d]", i), "use an address or a network, such as 203.0.113.0/24"))
		}
	}
	seen := map[string]bool{}
	for i, w := range s.Warnings.Off {
		if !slices.Contains(WarningKinds, w) || seen[w] {
			fields = append(fields, badField(fmt.Sprintf("spec.warnings.off[%d]", i), "use disk_full, memory_creep, restart_loop, error_spike, login_attack, mail_volume or kernel_error, each once"))
		}
		seen[w] = true
	}
	if o := s.Export.OTel; o != nil {
		if err := checkCollectorURL(o.Endpoint); err != "" {
			fields = append(fields, badField("spec.export.otel.endpoint", err))
		}
	}
	return invalid(fields)
}

// checkCollectorURL says what is wrong with a collector's address.
func checkCollectorURL(raw string) string {
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http"):
		return "use an http or https address, such as https://otel.example.com:4318"
	case u.User != nil:
		return "put credentials in the headers, not the address, which isn't kept as a secret"
	case u.RawQuery != "" || u.Fragment != "":
		return "leave out the query and the fragment"
	}
	return ""
}

var (
	dnsName     = lazyregexp.New(`^([A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9])?\.)*[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.?$`)
	statusCode  = lazyregexp.New(`^[1-5][0-9]{2}$`)
	unitStates  = []string{"active", "inactive", "failed", "activating", "deactivating", "reloading"}
	certNamePat = lazyregexp.New(`^(\*\.)?([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)*[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
)

// validHost reports whether host is a name or an address a check may name.
func validHost(host string) bool {
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	return len(host) <= 253 && dnsName.MatchString(host)
}

// checkTarget says what is wrong with a check's target, or "" when nothing
// is. Accounts' checks run from the panel on their behalf, so they may
// only reach public addresses; names are checked once they resolve.
func checkTarget(typ, target string, account bool) (string, string) {
	public := func(host string) string {
		if a, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil && account && !(notify.Guard{}).Allowed(a) {
			return "an account's checks may only reach public addresses"
		}
		return ""
	}
	switch typ {
	case CheckHTTP:
		u, err := url.Parse(target)
		switch {
		case err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https"):
			return "spec.target", "use an http or https address, such as https://example.com/"
		case u.User != nil:
			return "spec.target", "leave the password out of the address, which isn't kept as a secret"
		case !validHost(u.Hostname()):
			return "spec.target", "the address's host isn't a name or an address"
		}
		if why := public(u.Hostname()); why != "" {
			return "spec.target", why
		}
	case CheckTCP, CheckTLS:
		host, port, err := net.SplitHostPort(target)
		if err != nil || !validHost(host) {
			return "spec.target", "use host:port, such as example.com:443"
		}
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return "spec.target", "the port must be between 1 and 65535"
		}
		if why := public(host); why != "" {
			return "spec.target", why
		}
	case CheckDNS:
		if len(target) > 253 || !dnsName.MatchString(target) {
			return "spec.target", "use a name, such as example.com"
		}
	case CheckUnit:
		if account {
			return "spec.type", "only the server's own checks may watch systemd units"
		}
		if !system.ValidUnitName(target) {
			return "spec.target", "use a unit's name, such as nginx.service"
		}
	}
	return "", ""
}

func validateCheck(ctx context.Context, obj, old *store.Object[CheckSpec, CheckStatus]) error {
	var fields []i18n.FieldError
	s := obj.Spec
	account := obj.Scope.Level != store.ScopeServer
	if path, why := checkTarget(s.Type, s.Target, account); why != "" {
		fields = append(fields, badField(path, why))
	}
	switch s.Type {
	case CheckHTTP:
		if s.Expect != "" && !statusCode.MatchString(s.Expect) {
			fields = append(fields, badField("spec.expect", "use a status code, such as 200"))
		}
	case CheckTLS:
		if s.Expect != "" && !certNamePat.MatchString(s.Expect) {
			fields = append(fields, badField("spec.expect", "use the name the certificate must be valid for"))
		}
	case CheckDNS:
		if s.Expect != "" {
			a, err := netip.ParseAddr(s.Expect)
			switch {
			case err != nil:
				fields = append(fields, badField("spec.expect", "use the address the name must resolve to"))
			case account && !(notify.Guard{}).Allowed(a):
				// An account's check only sees a name's public addresses.
				fields = append(fields, badField("spec.expect", "an account's checks may only expect public addresses"))
			}
		}
	case CheckUnit:
		if s.Expect != "" && !slices.Contains(unitStates, s.Expect) {
			fields = append(fields, badField("spec.expect", "use active, inactive, failed, activating, deactivating or reloading"))
		}
	}
	if s.Contains != "" && s.Type != CheckHTTP {
		fields = append(fields, badField("spec.contains", "only http checks read a page"))
	}
	if strings.ContainsAny(s.Contains, "\r\n\x00") {
		fields = append(fields, badField("spec.contains", "use text on one line"))
	}
	if s.IntervalSeconds != 0 && s.IntervalSeconds < minCheckInterval {
		fields = append(fields, badField("spec.intervalSeconds", fmt.Sprintf("run it every %d seconds or less often", minCheckInterval)))
	}
	if s.Resource != "" {
		if why := sameOwner(ctx, s.Resource, obj.Scope); why != "" {
			fields = append(fields, badField("spec.resource", why))
		}
	}
	return invalid(fields)
}

// sameOwner says why a resource a monitoring resource names isn't one it
// may watch: an account's may only name the account's own.
func sameOwner(ctx context.Context, id store.ID, scope store.Scope) string {
	if !id.Valid() {
		return "use a resource's ID"
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return ""
	}
	r, err := rd.Get(ctx, id)
	if err != nil || r.Deleted() {
		return "there is no such resource"
	}
	if scope.Level != store.ScopeServer && r.Scope != scope {
		return "it belongs to someone else"
	}
	return ""
}

func validateAlertRule(ctx context.Context, obj, old *store.Object[AlertRuleSpec, AlertRuleStatus]) error {
	var fields []i18n.FieldError
	s := obj.Spec
	c := s.Condition
	server := obj.Scope.Level == store.ScopeServer
	switch c.Type {
	case CondMetric:
		info, ok := metricInfo(c.Metric)
		switch {
		case c.Metric == "":
			fields = append(fields, i18n.Field("spec.condition.metric", i18n.ErrRequired))
		case !ok:
			fields = append(fields, badField("spec.condition.metric", "use a metric Racksail records, such as system.cpu or resource.memory"))
		case !server && info.Of != OfResource && info.Of != OfCheck:
			fields = append(fields, badField("spec.condition.metric", "an account's rules watch its own resources' metrics"))
		}
		if !server {
			if c.Target == "" {
				fields = append(fields, i18n.Field("spec.condition.target", i18n.ErrRequired))
			} else if why := sameOwner(ctx, store.ID(c.Target), obj.Scope); why != "" {
				fields = append(fields, badField("spec.condition.target", why))
			}
		}
		if strings.ContainsAny(c.Target, "\x00\n") {
			fields = append(fields, badField("spec.condition.target", "use one line"))
		}
	case CondCheck:
		if c.Check != "" {
			if why := sameOwner(ctx, c.Check, obj.Scope); why != "" {
				fields = append(fields, badField("spec.condition.check", why))
			}
		}
	case CondService:
		if c.Resource != "" {
			if why := sameOwner(ctx, c.Resource, obj.Scope); why != "" {
				fields = append(fields, badField("spec.condition.resource", why))
			}
		}
	case CondWarning:
	case CondEvent:
		if len(c.Events) == 0 {
			fields = append(fields, i18n.Field("spec.condition.events", i18n.ErrRequired))
		}
		for i, p := range c.Events {
			if !events.ValidPattern(p) {
				fields = append(fields, badField(fmt.Sprintf("spec.condition.events[%d]", i), "use an event type or a pattern, such as backups.run.failed or *.failed"))
			}
		}
	case CondSecurity:
		if !server {
			fields = append(fields, badField("spec.condition.type", "security updates and vulnerabilities are the server's"))
		}
		if c.Security == "" {
			fields = append(fields, i18n.Field("spec.condition.security", i18n.ErrRequired))
		}
	}
	if len(s.Channels) > 0 && !server {
		fields = append(fields, badField("spec.channels", "notification channels are the server's; an account's alerts reach its people by their notification settings"))
	}
	if rd, ok := store.ReaderFrom(ctx); ok {
		for i, ch := range s.Channels {
			r, err := rd.Get(ctx, ch)
			if err != nil || r.Deleted() || r.Kind != notify.ChannelKind.Name() {
				fields = append(fields, badField(fmt.Sprintf("spec.channels[%d]", i), "there is no such notification channel"))
			}
		}
	}
	if s.Severity == events.SeverityInfo {
		fields = append(fields, badField("spec.severity", "use notice, warning, error or critical"))
	}
	return invalid(fields)
}

func validateSiteAnalytics(ctx context.Context, obj, old *store.Object[SiteAnalyticsSpec, SiteAnalyticsStatus]) error {
	var fields []i18n.FieldError
	s := obj.Spec
	switch {
	case s.Site == "":
		fields = append(fields, i18n.Field("spec.site", i18n.ErrRequired))
	case old != nil && old.Spec.Site != s.Site:
		fields = append(fields, badField("spec.site", "analytics stay with the site they were turned on for; turn them on for the other site instead"))
	default:
		if why := analyticsSite(ctx, s.Site, obj.Scope); why != "" {
			fields = append(fields, badField("spec.site", why))
		}
	}
	for i, n := range s.Ignore {
		if _, ok := parseNetwork(n); !ok {
			fields = append(fields, badField(fmt.Sprintf("spec.ignore[%d]", i), "use an address or a network, such as 198.51.100.0/24"))
		}
	}
	return invalid(fields)
}

// analyticsSite says why a site can't have analytics of an owner: it has
// to be one of the owner's websites.
func analyticsSite(ctx context.Context, id store.ID, scope store.Scope) string {
	if !id.Valid() {
		return "use a site's ID"
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return ""
	}
	r, err := rd.Get(ctx, id)
	switch {
	case err != nil || r.Deleted():
		return "there is no such site"
	case r.Kind != webSiteKind:
		return "only sites have visitor analytics"
	case r.Scope != scope:
		return "it belongs to someone else"
	}
	return ""
}
