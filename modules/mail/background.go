package mail

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What the module does on its own while it is on: every quarter of an
// hour it collects the reports the mail service received, checks the
// queue and the quarantine, and rotates the DKIM keys of domains that ask
// for it.

// Job types.
const (
	JobCollect = "mail.collect"
)

// Events the module publishes beside its kinds' own.
const (
	EventReportReceived = "mail.report.received"
	EventQueueBacklog   = "mail.queue.backlog"
	EventQueueCleared   = "mail.queue.cleared"
	EventQuarantined    = "mail.quarantine.held"
	EventImportFinished = "mail.import.finished"
	EventImportFailed   = "mail.import.failed"
)

// ReportReceivedData describes a report that arrived.
type ReportReceivedData struct {
	Type     string `json:"type" enum:"dmarc,tls" doc:"dmarc or tls"`
	Domain   string `json:"domain" doc:"The domain it is about"`
	Org      string `json:"org" doc:"Who sent it"`
	Messages int64  `json:"messages" doc:"Messages, or connections for a TLS report, it counts"`
	Failed   int64  `json:"failed" doc:"Of those, how many failed"`
}

// QueueData says how the queue stands.
type QueueData struct {
	Messages int `json:"messages" doc:"Messages waiting"`
	Deferred int `json:"deferred" doc:"Of those, how many failed to go out and wait to be tried again"`
	Held     int `json:"held" doc:"Messages held in quarantine"`
}

// ImportFinishedData is what a copy of mail did.
type ImportFinishedData struct {
	Mailbox string `json:"mailbox" doc:"The mailbox mail was copied into"`
	Copied  int    `json:"copied" doc:"Messages copied"`
	Skipped int    `json:"skipped" doc:"Messages it had already"`
}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventReportReceived, Description: "A DMARC or TLS report about a mail domain arrived.", Severity: events.SeverityInfo, Data: ReportReceivedData{}},
		{Name: EventQueueBacklog, Description: "Many messages wait in the mail queue.", Severity: events.SeverityWarning, Data: QueueData{}},
		{Name: EventQueueCleared, Description: "Few messages wait in the mail queue again, after many did.", Severity: events.SeverityNotice, Data: QueueData{}, Ends: []string{EventQueueBacklog}},
		{Name: EventQuarantined, Description: "The spam filter held messages in quarantine for someone to release or delete.", Severity: events.SeverityNotice, Data: QueueData{}},
		{Name: EventImportFinished, Description: "Mail was copied into a mailbox.", Severity: events.SeverityInfo, Data: ImportFinishedData{}},
		{Name: EventImportFailed, Description: "Copying mail into a mailbox failed.", Severity: events.SeverityError},
	}
}

// backlog is how many deferred messages make the queue worth a warning.
const backlog = 100

// watchState is what the last check of the queue found.
type watchState struct {
	mu       sync.Mutex
	checked  time.Time
	queue    QueueData
	reported QueueData
}

func (w *watchState) get() (QueueData, time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.queue, w.checked
}

// registerJobs gives the job queue the module's handlers, once.
func (m *Module) registerJobs(q jobs.Queue) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.handled || q == nil {
		return
	}
	m.handled = true
	_ = q.Handle(jobs.Type{Name: JobImport, Timeout: 24 * time.Hour, Run: m.handleImport})
	_ = q.Handle(jobs.Type{Name: JobCollect, Timeout: 30 * time.Minute, Resume: true, Run: m.handleCollect})
}

// background runs the module's periodic work, and follows the network's
// assignments of addresses, until ctx ends.
func (m *Module) background(ctx context.Context, done chan struct{}, assigned *events.Subscription) {
	defer close(done)
	followed := make(chan struct{})
	go func() {
		defer close(followed)
		m.followAddresses(ctx, assigned)
	}()
	defer func() { <-followed }()
	t := time.NewTicker(15 * time.Minute)
	defer t.Stop()
	// A first pass soon after starting, once the panel is up.
	first := time.NewTimer(time.Minute)
	defer first.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-first.C:
		case <-t.C:
		}
		m.periodic(ctx)
	}
}

// periodic queues the collection of reports and checks the rest, while
// the mail server is set up.
func (m *Module) periodic(ctx context.Context) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	domains, err := exists(ctx, svc.Store, kindDomain)
	if err != nil || !domains {
		return
	}
	// In case the panel stopped before a customer's first domain got the
	// server's settings.
	m.ensureServer(ctx, nil)
	if svc.Jobs != nil {
		if _, err := svc.Jobs.Enqueue(ctx, JobCollect, struct{}{}, jobs.Options{Title: "Collect DMARC and TLS reports", Actor: auth.System("mail")}); err != nil && svc.Log != nil {
			svc.Log.Warn("queuing the collection of mail reports", "error", err)
		}
	}
	m.checkQueue(ctx)
	m.rotateDue(ctx)
}

// checkQueue looks at the queue and the quarantine, and says when they
// need attention.
func (m *Module) checkQueue(ctx context.Context) {
	svc := m.services()
	q, err := ListQueue.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return
	}
	var data QueueData
	for _, msg := range q.Messages {
		data.Messages++
		switch msg.Queue {
		case "deferred":
			data.Deferred++
		case "hold":
			data.Held++
		}
	}
	m.watch.mu.Lock()
	prev := m.watch.reported
	m.watch.queue, m.watch.checked = data, time.Now()
	if data.Deferred >= backlog && prev.Deferred < backlog {
		m.watch.reported.Deferred = data.Deferred
		m.watch.mu.Unlock()
		_ = svc.Events.Publish(ctx, events.Event{Type: EventQueueBacklog, Severity: events.SeverityWarning, Scope: store.ServerScope(),
			Message: fmt.Sprintf("%d messages wait to be sent again; the message trace says why.", data.Deferred), Data: eventData(data)})
	} else {
		cleared := data.Deferred < backlog && prev.Deferred >= backlog
		if data.Deferred < backlog {
			m.watch.reported.Deferred = 0
		}
		m.watch.mu.Unlock()
		if cleared {
			_ = svc.Events.Publish(ctx, events.Event{Type: EventQueueCleared, Severity: events.SeverityNotice, Scope: store.ServerScope(),
				Message: fmt.Sprintf("The backlog in the mail queue is gone: %d messages wait to be sent again.", data.Deferred), Data: eventData(data)})
		}
	}
	m.watch.mu.Lock()
	newlyHeld := data.Held > m.watch.reported.Held
	m.watch.reported.Held = data.Held
	m.watch.mu.Unlock()
	if newlyHeld {
		_ = svc.Events.Publish(ctx, events.Event{Type: EventQuarantined, Severity: events.SeverityNotice, Scope: store.ServerScope(),
			Message: fmt.Sprintf("%d messages are held in quarantine.", data.Held), Data: eventData(data)})
	}
}

// rotateDue rotates the DKIM keys of domains whose keys are older than
// they ask for, a step at a time: publishing the next key, and signing
// with it a rotation later.
func (m *Module) rotateDue(ctx context.Context) {
	svc := m.services()
	if svc.Pipeline == nil {
		return
	}
	domains, _, err := Domain.List(ctx, svc.Store, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return
	}
	for _, d := range domains {
		k := d.Spec.DKIM
		if d.Deleted() || k.Mode == "off" || k.RotateEveryDays <= 0 {
			continue
		}
		due := k.RotatedAt.IsZero() && time.Since(d.CreatedAt) > time.Duration(k.RotateEveryDays)*24*time.Hour ||
			!k.RotatedAt.IsZero() && time.Since(k.RotatedAt) > time.Duration(k.RotateEveryDays)*24*time.Hour
		// A published key signs a few days after it went out.
		promote := k.Next != "" && !k.RotatedAt.IsZero() && time.Since(k.RotatedAt) > 3*24*time.Hour
		if !due && !promote {
			continue
		}
		_, err := svc.Pipeline.Submit(ctx, changeset.Request{
			Actor: auth.System("mail"), Title: "Rotate " + d.Spec.Name + "'s DKIM key",
			Changes: []changeset.Change{{Op: changeset.OpAction, Kind: kindDomain, ID: d.ID, Action: "rotate_dkim", Revision: d.Revision}},
		})
		if err != nil && svc.Log != nil {
			svc.Log.Warn("rotating a DKIM key", "domain", d.Spec.Name, "error", err)
		}
	}
}

// handleCollect reads the reports the mail service received, keeps those
// about domains here, and removes them from the server.
func (m *Module) handleCollect(ctx context.Context, job *jobs.Job, args json.RawMessage, rep jobs.Reporter) (any, error) {
	svc := m.services()
	if svc == nil {
		return nil, ErrNoSeed.New()
	}
	reports := m.reportStore()
	known := map[string]store.Scope{}
	domains, _, err := Domain.List(ctx, svc.Store, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return nil, err
	}
	for _, d := range domains {
		if !d.Deleted() {
			known[d.Spec.Name] = d.Scope
		}
	}
	kept := 0
	for range 20 {
		batch, err := ReadReports.Call(ctx, svc.Agent, ReportsInput{Max: 50}, agent.CallOptions{})
		if err != nil {
			return nil, err
		}
		if len(batch.Files) == 0 {
			break
		}
		var done []string
		for _, f := range batch.Files {
			done = append(done, f.Name)
			received := receivedOf(f.Name)
			dmarc, tls, err := ParseReportMessage(f.Data, received)
			if err != nil {
				rep.Log(slog.LevelInfo, "left out a message that holds no report", "file", f.Name)
				continue
			}
			for _, r := range dmarc {
				scope, ok := known[r.Domain]
				if !ok {
					continue
				}
				if added, err := reports.AddDMARC(ctx, r); err != nil {
					return nil, err
				} else if added {
					kept++
					m.reportEvent(ctx, scope, ReportReceivedData{Type: "dmarc", Domain: r.Domain, Org: r.Org, Messages: r.Messages, Failed: r.Failed})
				}
			}
			for _, r := range tls {
				scope, ok := known[r.Domain]
				if !ok {
					continue
				}
				if added, err := reports.AddTLS(ctx, r); err != nil {
					return nil, err
				} else if added {
					kept++
					m.reportEvent(ctx, scope, ReportReceivedData{Type: "tls", Domain: r.Domain, Org: r.Org, Messages: r.Successful + r.Failed, Failed: r.Failed})
				}
			}
		}
		if _, err := RemoveReports.Call(ctx, svc.Agent, RemoveReportsInput{Names: done}, agent.CallOptions{}); err != nil {
			return nil, err
		}
		rep.Log(slog.LevelInfo, "collected reports", "messages", len(done))
	}
	days := defaultReportDays
	if srv, err := serverOf(ctx, svc.Store); err == nil && srv != nil && srv.Spec.ReportDays > 0 {
		days = srv.Spec.ReportDays
	}
	if err := reports.Prune(ctx, time.Now().AddDate(0, 0, -days)); err != nil {
		return nil, err
	}
	return map[string]int{"kept": kept}, nil
}

// eventData encodes an event's data.
func eventData(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

// receivedOf reads when the mail service received a report from its
// file's name.
func receivedOf(name string) time.Time {
	head, _, _ := strings.Cut(name, "-")
	var ns int64
	if _, err := fmt.Sscanf(head, "%d", &ns); err == nil && ns > 0 {
		return time.Unix(0, ns).UTC()
	}
	return time.Now().UTC()
}

func (m *Module) reportEvent(ctx context.Context, scope store.Scope, data ReportReceivedData) {
	svc := m.services()
	severity := events.SeverityInfo
	msg := fmt.Sprintf("%s sent a %s report about %s: %d of %d failed.", data.Org, strings.ToUpper(data.Type), data.Domain, data.Failed, data.Messages)
	if data.Failed > 0 {
		severity = events.SeverityNotice
	}
	_ = svc.Events.Publish(ctx, events.Event{Type: EventReportReceived, Severity: severity, Kind: kindDomain, Scope: scope, Message: msg, Data: eventData(data)})
}
