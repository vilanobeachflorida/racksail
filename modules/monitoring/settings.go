package monitoring

import (
	"context"
	"net/netip"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Defaults of the settings, which a spec's empty fields stand for.
const (
	defaultMinuteHours   = 48
	minMinuteHours       = 2
	defaultHourDays      = 90
	defaultSystemMaxMB   = 2048
	defaultSystemDays    = 30
	defaultAccountMaxMB  = 256
	defaultAccountDays   = 14
	defaultAccessDays    = 30
	defaultDiskDays      = 7
	defaultLoginFailures = 30
	defaultErrorFactor   = 5
	defaultMailFactor    = 4
	defaultKernelDays    = 7
	defaultExportSeconds = 60
)

// settingsOf is the module's settings with their defaults.
type settingsOf struct {
	SettingsSpec
	// ID is the settings resource's; empty while there is none.
	ID store.ID
}

// settings reads the module's settings, the defaults when there are none.
func (m *Module) settings(ctx context.Context) settingsOf {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return settingsOf{}
	}
	obj, err := settingsResource(ctx, svc.Store)
	if err != nil || obj == nil || obj.Deleted() {
		return settingsOf{}
	}
	return settingsOf{SettingsSpec: obj.Spec, ID: obj.ID}
}

// settingsResource returns the settings resource, or nil while there is
// none.
func settingsResource(ctx context.Context, rd store.Reader) (*store.Object[SettingsSpec, SettingsStatus], error) {
	page, _, err := Settings.List(ctx, rd, store.Query{Limit: 1})
	if err != nil || len(page) == 0 {
		return nil, err
	}
	return page[0], nil
}

func orDefault(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

func (s settingsOf) retention() retention {
	r := retention{
		Minutes: time.Duration(max(orDefault(s.Retention.MinuteHours, defaultMinuteHours), minMinuteHours)) * time.Hour,
		Hours:   time.Duration(orDefault(s.Retention.HourDays, defaultHourDays)) * 24 * time.Hour,
	}
	if s.Retention.DayDays > 0 {
		r.Days = time.Duration(s.Retention.DayDays) * 24 * time.Hour
	}
	return r
}

func (s settingsOf) accessDays() int { return orDefault(s.Logs.AccessDays, defaultAccessDays) }

// analyticsOn reports whether visitors are counted.
func (s settingsOf) analyticsOn() bool { return !s.Analytics.Off }

// ignored reports whether visits from an address aren't counted.
func (s settingsOf) ignored(addr netip.Addr) bool {
	for _, n := range s.Analytics.Ignore {
		if p, ok := parseNetwork(n); ok && p.Contains(addr.Unmap()) {
			return true
		}
	}
	return false
}

// warningOn reports whether an early warning is raised.
func (s settingsOf) warningOn(kind string) bool { return !slices.Contains(s.Warnings.Off, kind) }

func (s settingsOf) diskDays() int { return orDefault(s.Warnings.DiskDays, defaultDiskDays) }
func (s settingsOf) loginFailures() int {
	return orDefault(s.Warnings.LoginFailures, defaultLoginFailures)
}
func (s settingsOf) errorFactor() int { return orDefault(s.Warnings.ErrorFactor, defaultErrorFactor) }
func (s settingsOf) mailFactor() int  { return orDefault(s.Warnings.MailFactor, defaultMailFactor) }
func (s settingsOf) kernelDays() int  { return orDefault(s.Warnings.KernelDays, defaultKernelDays) }

// otel returns the collector to send metrics to, if one is set and on.
func (s settingsOf) otel() *OTelExport {
	if o := s.Export.OTel; o != nil && !o.Disabled && o.Endpoint != "" {
		return o
	}
	return nil
}

func (o *OTelExport) interval() time.Duration {
	return time.Duration(orDefault(o.IntervalSeconds, defaultExportSeconds)) * time.Second
}
