package automations

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Marks the module keeps its place by.
const (
	// markEvents is the sequence number of the last event looked at.
	markEvents = "events"
	// markSchedule prefixes when each schedule last fired.
	markSchedule = "schedule/"
	// markKey holds the webhook signing key when there is no secret store.
	markKey = "webhook-key"
)

// fireSchedules starts a run for every schedule that came due. A schedule
// seen for the first time only starts counting, and one that missed
// several times while the panel was down fires once. A paused workflow's
// schedules come due and start nothing, so resuming it runs nothing for
// the times it missed while it was paused.
func (m *Module) fireSchedules(ctx context.Context, svc *modules.Services, workflows []*store.Object[WorkflowSpec, WorkflowStatus], now time.Time) {
	rec := m.records()
	for _, wf := range workflows {
		for _, t := range wf.Spec.Triggers {
			if t.Type != TriggerSchedule {
				continue
			}
			key := markSchedule + string(wf.ID) + "/" + t.ID
			last, err := rec.Mark(ctx, key)
			if err != nil {
				continue
			}
			from, perr := store.ParseTime(last)
			if last == "" || perr != nil {
				_ = rec.SetMark(ctx, key, store.FormatTime(now))
				continue
			}
			next, err := scheduleNext(t, from)
			if err != nil || next.IsZero() || next.After(now) {
				continue
			}
			_ = rec.SetMark(ctx, key, store.FormatTime(now))
			if wf.Spec.Disabled {
				continue
			}
			_, err = m.start(ctx, svc, wf, startRequest{At: next, Trigger: RunTrigger{Type: TriggerSchedule, ID: t.ID, Data: map[string]any{"time": next.Format(time.RFC3339)}}})
			if err != nil {
				m.warn(svc, "starting a scheduled run", err)
			}
		}
	}
}

// nextRuns says when each schedule of a workflow next fires.
func (m *Module) nextRuns(ctx context.Context, wf *store.Object[WorkflowSpec, WorkflowStatus]) []NextRun {
	var out []NextRun
	for _, t := range wf.Spec.Triggers {
		if t.Type != TriggerSchedule || wf.Spec.Disabled {
			continue
		}
		from := m.clock()
		if last, err := m.records().Mark(ctx, markSchedule+string(wf.ID)+"/"+t.ID); err == nil && last != "" {
			if at, err := store.ParseTime(last); err == nil {
				from = at
			}
		}
		if next, err := scheduleNext(t, from); err == nil && !next.IsZero() {
			out = append(out, NextRun{Trigger: t.ID, At: next})
		}
	}
	return out
}

// timeline is the event log, which the module follows with a cursor of
// its own, as webhooks and notifications do.
type timeline interface {
	EventsAfter(ctx context.Context, seq int64, limit int) ([]events.Event, error)
	LastSeq(ctx context.Context) (int64, error)
}

// followEvents starts runs for the events published since the last pass.
// The first pass only takes its place at the end of the timeline.
func (m *Module) followEvents(ctx context.Context, svc *modules.Services, workflows []*store.Object[WorkflowSpec, WorkflowStatus]) {
	tl, ok := svc.Events.(timeline)
	if !ok {
		return
	}
	rec := m.records()
	mark, err := rec.Mark(ctx, markEvents)
	if err != nil {
		return
	}
	cursor, perr := strconv.ParseInt(mark, 10, 64)
	if mark == "" || perr != nil {
		if last, err := tl.LastSeq(ctx); err == nil {
			_ = rec.SetMark(ctx, markEvents, strconv.FormatInt(last, 10))
		}
		return
	}
	var watching []*store.Object[WorkflowSpec, WorkflowStatus]
	for _, wf := range workflows {
		if wf.Spec.Disabled {
			continue
		}
		for _, t := range wf.Spec.Triggers {
			if t.Type == TriggerEvent {
				watching = append(watching, wf)
				break
			}
		}
	}
	limit := m.settingsOf(ctx).EventsPerMinute
	for range 10 {
		batch, err := tl.EventsAfter(ctx, cursor, 200)
		if err != nil || len(batch) == 0 {
			return
		}
		for _, e := range batch {
			cursor = max(cursor, e.Seq)
			for _, wf := range watching {
				t, ok := m.matches(ctx, svc, wf, e)
				if !ok {
					continue
				}
				if !m.allowEventRun(wf.ID, limit) {
					m.warn(svc, "an event didn't start a run", errTooMany(wf.Spec.Name))
					continue
				}
				data := eventView(e)
				_, err := m.start(ctx, svc, wf, startRequest{At: e.Time, Trigger: RunTrigger{Type: TriggerEvent, ID: t.ID, Event: e.ID, EventType: e.Type, Data: data}})
				if err != nil {
					m.warn(svc, "starting a run for an event", err)
				}
			}
		}
		_ = rec.SetMark(ctx, markEvents, strconv.FormatInt(cursor, 10))
		if len(batch) < 200 {
			return
		}
	}
}

type errTooMany string

func (e errTooMany) Error() string {
	return string(e) + " started as many runs for events this minute as the module's settings allow"
}

// minuteCounter counts what each workflow started in the current minute.
type minuteCounter struct {
	minute int64
	counts map[store.ID]int
}

func (c *minuteCounter) allow(now time.Time, id store.ID, limit int) bool {
	minute := now.Unix() / 60
	if c.counts == nil || c.minute != minute {
		c.counts, c.minute = map[store.ID]int{}, minute
	}
	if c.counts[id] >= limit {
		return false
	}
	c.counts[id]++
	return true
}

// allowEventRun counts the runs events start for a workflow in a minute,
// so a burst of events, or workflows that set each other off, can't start
// runs without end.
func (m *Module) allowEventRun(id store.ID, limit int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.eventRuns.allow(m.now(), id, limit)
}

// allowDelivery counts the deliveries a workflow's webhooks take in a
// minute, so a leaked address can't flood the queue.
func (m *Module) allowDelivery(id store.ID, limit int) (bool, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	return m.webhookRuns.allow(now, id, limit), 60 - now.Second()
}

// matches returns the trigger of a workflow an event sets off. A workflow
// never sets itself off, and sees only the events of where it belongs.
func (m *Module) matches(ctx context.Context, svc *modules.Services, wf *store.Object[WorkflowSpec, WorkflowStatus], e events.Event) (Trigger, bool) {
	if e.Subject == wf.ID || (e.Actor != nil && e.Actor.Type == auth.ActorAutomation && e.Actor.ID == wf.ID) {
		return Trigger{}, false
	}
	if !covers(ctx, svc, wf.Scope, e.Scope) {
		return Trigger{}, false
	}
	for _, t := range wf.Spec.Triggers {
		if t.Type != TriggerEvent || !events.MatchTypes(t.Events, e.Type) {
			continue
		}
		if t.MinSeverity != "" && !e.Severity.AtLeast(events.Severity(t.MinSeverity)) {
			continue
		}
		if t.Filter != "" {
			ok, err := m.exprs.truth(t.Filter, scope{"event": eventView(e), "workflow": map[string]any{"id": string(wf.ID), "name": wf.Spec.Name}})
			if err != nil || !ok {
				continue
			}
		}
		return t, true
	}
	return Trigger{}, false
}

// covers reports whether a workflow where outer belongs sees what belongs
// to inner: the server sees everything, a reseller its customers' accounts.
func covers(ctx context.Context, svc *modules.Services, outer, inner store.Scope) bool {
	if outer.Level == store.ScopeServer || outer == inner {
		return true
	}
	if gc, ok := svc.Authorizer.(auth.GrantChecker); ok && outer.Level == store.ScopeReseller {
		ok, err := gc.Covers(ctx, outer, inner)
		return err == nil && ok
	}
	return false
}

// eventView is an event as expressions read it.
func eventView(e events.Event) map[string]any {
	var data any
	if len(e.Data) > 0 {
		_ = json.Unmarshal(e.Data, &data)
	}
	out := map[string]any{
		"id": string(e.ID), "type": e.Type, "severity": string(e.Severity), "subject": string(e.Subject), "kind": e.Kind,
		"scope": e.Scope.String(), "message": e.Message, "data": data, "time": e.Time.UTC().Format(time.RFC3339),
	}
	if e.Actor != nil {
		out["actor"] = map[string]any{"type": string(e.Actor.Type), "id": string(e.Actor.ID), "name": e.Actor.Name}
	}
	return out
}

// newNonce returns what makes a webhook's address unique.
func newNonce() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// webhookKey is the key webhook addresses are signed with: a secret of
// the module's own, made the first time it is needed.
func (m *Module) webhookKey(ctx context.Context, svc *modules.Services) ([]byte, error) {
	m.mu.Lock()
	key := m.key
	m.mu.Unlock()
	if key != nil {
		return key, nil
	}
	var ref secrets.Ref
	if svc.Secrets != nil && svc.Modules != nil {
		if owner, ok := svc.Modules.Resource(ID); ok {
			ref = secrets.NewRef(owner, markKey)
		}
	}
	if ref != "" {
		if v, err := svc.Secrets.Get(ctx, ref); err == nil && len(v) >= 32 {
			key = v
		}
	} else if v, err := m.records().Mark(ctx, markKey); err == nil && len(v) >= 64 {
		key, _ = hex.DecodeString(v)
	}
	if key == nil {
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		var err error
		if ref != "" {
			err = svc.Secrets.Put(ctx, ref, key)
		} else {
			err = m.records().SetMark(ctx, markKey, hex.EncodeToString(key))
		}
		if err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	m.key = key
	m.mu.Unlock()
	return key, nil
}

// signature signs a webhook trigger's address.
func signature(key []byte, wf store.ID, trigger, nonce string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(string(wf) + "\n" + trigger + "\n" + nonce))
	return hex.EncodeToString(mac.Sum(nil))[:40]
}

// webhookPath is where a webhook trigger listens, signature included.
func webhookPath(wf store.ID, trigger, sig string) string {
	return api.Prefix + "/" + ID + "/webhooks/" + string(wf) + "/" + trigger + "?signature=" + sig
}

// webhookURL is where a webhook trigger listens with a nonce, signature
// included: on the panel's hostname when it is set, as a path otherwise.
func webhookURL(svc *modules.Services, key []byte, wf store.ID, trigger, nonce string) (url, path string) {
	path = webhookPath(wf, trigger, signature(key, wf, trigger, nonce))
	if host := strings.TrimSpace(svc.Config.Panel.Hostname); host != "" {
		return "https://" + host + path, path
	}
	return path, path
}

// receive starts a run for a delivery to a webhook, when its signature is
// the workflow's. Anything else answers as if there were no webhook.
func (m *Module) receive(ctx context.Context, svc *modules.Services, id store.ID, trigger, sig string, body []byte, headers map[string]string) (*Run, error) {
	if off(svc) {
		return nil, ErrBadSignal.New()
	}
	wf, err := Workflow.Get(ctx, svc.Store, id)
	if err != nil || wf.Deleted() || wf.Spec.Disabled {
		return nil, ErrBadSignal.New()
	}
	var t *Trigger
	for i := range wf.Spec.Triggers {
		if wf.Spec.Triggers[i].ID == trigger && wf.Spec.Triggers[i].Type == TriggerWebhook {
			t = &wf.Spec.Triggers[i]
		}
	}
	// A webhook nobody made an address for has none.
	if t == nil || t.Nonce == "" {
		return nil, ErrBadSignal.New()
	}
	key, err := m.webhookKey(ctx, svc)
	if err != nil {
		return nil, err
	}
	want := signature(key, wf.ID, t.ID, t.Nonce)
	if subtle.ConstantTimeCompare([]byte(want), []byte(sig)) != 1 {
		return nil, ErrBadSignal.New()
	}
	if ok, wait := m.allowDelivery(wf.ID, m.settingsOf(ctx).WebhooksPerMinute); !ok {
		return nil, i18n.ErrRateLimited.New("retryAfter", wait)
	}
	var payload any
	if len(body) > 0 && json.Unmarshal(body, &payload) != nil {
		payload = string(body)
	}
	data := map[string]any{"body": payload, "headers": headers}
	run, err := m.start(ctx, svc, wf, startRequest{Trigger: RunTrigger{Type: TriggerWebhook, ID: t.ID, Data: data}})
	if err != nil {
		return nil, err
	}
	return run, nil
}
