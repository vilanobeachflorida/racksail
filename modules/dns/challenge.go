package dns

import (
	"context"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// challenger publishes the edge's DNS-01 challenge records, which wildcard
// certificates need, in the zones this server keeps. Challenge records are
// short-lived and aren't settings, so they don't go through change sets:
// each is recorded in the audit log instead, and Knot DNS serves it signed
// at once.
type challenger struct{ m *Module }

var _ edge.DNSChallenger = (*challenger)(nil)

// PresentRecord implements edge.DNSChallenger.
func (c *challenger) PresentRecord(ctx context.Context, zone string, rec edge.DNSRecord) error {
	return c.set(ctx, zone, rec, false)
}

// CleanUpRecord implements edge.DNSChallenger.
func (c *challenger) CleanUpRecord(ctx context.Context, zone string, rec edge.DNSRecord) error {
	return c.set(ctx, zone, rec, true)
}

func (c *challenger) set(ctx context.Context, zone string, rec edge.DNSRecord, remove bool) error {
	m := c.m
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return edge.ErrNoDNS
	}
	zone = cleanName(zone)
	name := cleanName(rec.Name)
	fqdn := zone
	if name != "" && name != Apex && name != zone && !strings.HasSuffix(name, "."+zone) {
		fqdn = name + "." + zone
	} else if strings.HasSuffix(name, "."+zone) {
		fqdn = name
	}
	z, err := servingZone(ctx, svc.Store, fqdn)
	if err != nil {
		return err
	}
	if z == nil {
		return ErrChallengeZone.New("name", fqdn)
	}
	rel, _ := relativeName(fqdn, z.Spec.Name)
	value := strings.Trim(rec.Value, `"`)
	switch z.Spec.mode() {
	case ModeExternal:
		err = m.externalChallenge(ctx, svc.Store, z, fqdn, value, remove)
	default:
		_, err = PresentChallenge.Call(ctx, svc.Agent, ChallengeInput{Zone: z.Spec.Name, Name: rel, Value: value, Remove: remove}, agent.CallOptions{Owner: z.ID})
	}
	m.recordChallenge(ctx, z, fqdn, remove, err)
	return err
}

// externalChallenge adds the challenge's value to the TXT records an
// outside service has at the name, or takes it away.
func (m *Module) externalChallenge(ctx context.Context, rd store.Reader, z *store.Object[ZoneSpec, ZoneStatus], fqdn, value string, remove bool) error {
	p, conn, err := m.connectionOf(ctx, rd, z)
	if err != nil {
		return err
	}
	there, err := p.Records(ctx, z.Spec.Name)
	if err != nil {
		return ErrProviderFailed.New("provider", conn.Spec.Title, "reason", err.Error())
	}
	var values []string
	for _, r := range there {
		if r.Name == fqdn && r.Type == TypeTXT {
			values = append(values, r.Value)
		}
	}
	has := slices.Contains(values, value)
	switch {
	case remove && !has, !remove && has:
		return nil
	case remove:
		values = slices.DeleteFunc(values, func(v string) bool { return v == value })
	default:
		values = append(values, value)
	}
	if values == nil {
		values = []string{}
	}
	if err := p.SetRecords(ctx, z.Spec.Name, hooks.DNSRecordSet{Name: fqdn, Type: TypeTXT, TTL: 60, Values: values}); err != nil {
		return ErrProviderFailed.New("provider", conn.Spec.Title, "reason", err.Error())
	}
	return nil
}

// recordChallenge puts a challenge in the audit log and the timeline.
func (m *Module) recordChallenge(ctx context.Context, z *store.Object[ZoneSpec, ZoneStatus], fqdn string, remove bool, err error) {
	svc := m.services()
	verb, t := "Published", EventChallengePublished
	if remove {
		verb, t = "Took away", EventChallengeRemoved
	}
	summary := verb + " the certificate challenge record of " + fqdn
	if svc != nil && svc.Audit != nil {
		r := events.AuditRecord{
			Actor: systemActor, Action: "dns.zone.challenge", Kind: Zone.Name(), Subject: z.ID, Scope: z.Scope,
			Outcome: events.OutcomeSuccess, Summary: summary,
		}
		if err != nil {
			r.Outcome, r.Reason = events.OutcomeFailed, err.Error()
		}
		if aerr := svc.Audit.Record(context.WithoutCancel(ctx), r); aerr != nil && svc.Log != nil {
			svc.Log.Warn("recording a certificate challenge", "zone", z.Spec.Name, "error", aerr)
		}
	}
	if err == nil {
		m.publish(ctx, z.Meta, t, events.SeverityInfo, summary+".", ChallengeEvent{Name: fqdn})
	}
}
