package capabilitiestest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Mail is a fake of mail.sending answering with its Server.
type Mail struct {
	Server capabilities.MailSubmission
	// Err, when set, is what every call answers.
	Err error
}

var _ capabilities.PlatformMail = Mail{}

// NewMail returns a fake taking the panel's mail at host and port, without
// signing in or encryption, as a mail server on the same machine does.
func NewMail(host string, port int) Mail {
	return Mail{Server: capabilities.MailSubmission{
		Host: host, Port: port, Security: capabilities.SubmissionNone, From: "racksail@server.example.com", HELO: "server.example.com",
	}}
}

// Submission implements capabilities.PlatformMail.
func (m Mail) Submission(ctx context.Context) (capabilities.MailSubmission, error) {
	if m.Err != nil {
		return capabilities.MailSubmission{}, m.Err
	}
	return m.Server, nil
}

// Data is a fake of core.data, contributing what it was given.
type Data map[string]capabilities.Backup

var _ capabilities.DataContributions = Data{}

// NewData returns a fake with the contributions given.
func NewData(backups ...capabilities.Backup) Data {
	d := Data{}
	for _, b := range backups {
		d[b.Kind] = b
	}
	return d
}

// Backup implements capabilities.DataContributions.
func (d Data) Backup(kind string) (capabilities.Backup, bool) {
	b, ok := d[kind]
	return b, ok
}

// Kinds implements capabilities.DataContributions.
func (d Data) Kinds() []string {
	out := make([]string, 0, len(d))
	for k := range d {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Monitoring is a fake of monitoring.targets answering with what it holds.
type Monitoring struct {
	// Err, when set, is what every call answers.
	Err error

	mu      sync.Mutex
	targets []capabilities.MonitoringTarget
	samples []capabilities.MetricSample
}

var _ capabilities.MonitoringTargets = (*Monitoring)(nil)

// NewMonitoring returns a fake with the targets given.
func NewMonitoring(targets ...capabilities.MonitoringTarget) *Monitoring {
	return &Monitoring{targets: targets}
}

// Set replaces the samples Collect answers with.
func (m *Monitoring) Set(samples ...capabilities.MetricSample) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.samples = samples
}

// Targets implements capabilities.MonitoringTargets.
func (m *Monitoring) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	if m.Err != nil {
		return nil, m.Err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.targets), nil
}

// Collect implements capabilities.MonitoringTargets.
func (m *Monitoring) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	if m.Err != nil {
		return nil, m.Err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var errs []error
	for _, s := range m.samples {
		errs = append(errs, s.Validate())
	}
	return slices.Clone(m.samples), errors.Join(errs...)
}

// Usage is a fake of hosting.usage reporting what Set says accounts use.
type Usage struct {
	// Err, when set, is what every call answers.
	Err error
	// Now is when measurements are made; time.Now when nil.
	Now func() time.Time

	meters []capabilities.UsageMeter
	mu     sync.Mutex
	used   map[store.ID]map[string]int64
}

var _ capabilities.UsageReporter = (*Usage)(nil)

// NewUsage returns a fake with the meters given, every account using none
// of any.
func NewUsage(meters ...capabilities.UsageMeter) *Usage {
	return &Usage{meters: meters, used: map[store.ID]map[string]int64{}}
}

// Set says how much an account uses on a meter.
func (u *Usage) Set(account store.ID, meter string, value int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.used[account] == nil {
		u.used[account] = map[string]int64{}
	}
	u.used[account][meter] = value
}

// Meters implements capabilities.UsageReporter.
func (u *Usage) Meters() []capabilities.UsageMeter { return slices.Clone(u.meters) }

// Usage implements capabilities.UsageReporter.
func (u *Usage) Usage(ctx context.Context, rd store.Reader, account store.ID) ([]capabilities.UsageMeasurement, error) {
	if u.Err != nil {
		return nil, u.Err
	}
	now := time.Now
	if u.Now != nil {
		now = u.Now
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make([]capabilities.UsageMeasurement, 0, len(u.meters))
	for _, m := range u.meters {
		out = append(out, capabilities.UsageMeasurement{Meter: m.Name, Value: u.used[account][m.Name], At: now().UTC()})
	}
	return out, nil
}

// Restores is a fake of backups.restores: the resources it was told wait for
// their data.
type Restores struct {
	// Err, when set, is what Awaiting answers.
	Err error

	mu      sync.Mutex
	waiting map[store.ID]bool
}

var _ capabilities.DataRestores = (*Restores)(nil)

// NewRestores returns a fake that nothing waits for.
func NewRestores() *Restores { return &Restores{} }

// Await has only the resources given wait for their data from now on.
func (r *Restores) Await(ids ...store.ID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.waiting = map[store.ID]bool{}
	for _, id := range ids {
		r.waiting[id] = true
	}
}

// Awaiting implements capabilities.DataRestores.
func (r *Restores) Awaiting(ctx context.Context, rd store.Reader) (map[store.ID]bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.waiting), r.Err
}

// WorkUnderWay is a fake of core.under-way, with the work it was given.
type WorkUnderWay struct {
	// Err, when set, is what UnderWay answers.
	Err error

	mu   sync.Mutex
	work []capabilities.Work
}

var _ capabilities.WorkUnderWay = (*WorkUnderWay)(nil)

// NewWorkUnderWay returns a fake with the work given under way.
func NewWorkUnderWay(work ...capabilities.Work) *WorkUnderWay { return &WorkUnderWay{work: work} }

// Set has only the work given under way from now on.
func (w *WorkUnderWay) Set(work ...capabilities.Work) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.work = work
}

// UnderWay implements capabilities.WorkUnderWay.
func (w *WorkUnderWay) UnderWay(ctx context.Context, rd store.Reader) ([]capabilities.Work, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.work), w.Err
}

// Snapshots is a fake of backups.snapshots. Before answers with the steps
// Steps returns, none without it, and lists the snapshot as taken: one per
// resource, generation and reason, as the provider names them, so a
// preview and its apply give one restore point. It can't see the steps
// run, so it lists the snapshot from the first Before on.
type Snapshots struct {
	// Err, when set, is what every call answers.
	Err error
	// Steps returns the steps Before answers with.
	Steps func(req capabilities.SnapshotRequest) []agent.Step
	// Now is when snapshots are taken; time.Now when nil.
	Now func() time.Time

	mu       sync.Mutex
	taken    []restorePoint
	restored []string
}

var _ capabilities.SnapshotRequests = (*Snapshots)(nil)

// NewSnapshots returns a fake with no snapshots taken.
func NewSnapshots() *Snapshots { return &Snapshots{} }

// Restored lists the snapshots Restore was asked to put back, in order.
func (s *Snapshots) Restored() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.restored)
}

// Before implements capabilities.SnapshotRequests.
func (s *Snapshots) Before(ctx context.Context, rd store.Reader, req capabilities.SnapshotRequest) ([]agent.Step, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	if req.Resource == nil || req.Reason == "" {
		return nil, errors.New("a snapshot needs the resource whose data it takes and a reason")
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.ContainsFunc(s.taken, func(d restorePoint) bool {
		return d.Resource == req.Resource.ID && d.generation == req.Resource.Generation && d.Reason == req.Reason
	}) {
		taken := now().UTC()
		snap := restorePoint{DataSnapshot: capabilities.DataSnapshot{
			ID: fmt.Sprintf("%s@%d", req.Resource.ID, len(s.taken)+1), Resource: req.Resource.ID, Reason: req.Reason, Taken: taken,
		}, generation: req.Resource.Generation}
		if req.Keep > 0 {
			snap.Expires = taken.Add(req.Keep)
		}
		s.taken = append(s.taken, snap)
	}
	if s.Steps == nil {
		return nil, nil
	}
	return s.Steps(req), nil
}

// restorePoint is a snapshot with the generation of the resource it was
// asked for at.
type restorePoint struct {
	capabilities.DataSnapshot
	generation int64
}

// Snapshots implements capabilities.SnapshotRequests.
func (s *Snapshots) Snapshots(ctx context.Context, rd store.Reader, resource store.ID) ([]capabilities.DataSnapshot, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []capabilities.DataSnapshot
	for i := len(s.taken) - 1; i >= 0; i-- {
		if s.taken[i].Resource == resource {
			out = append(out, s.taken[i].DataSnapshot)
		}
	}
	return out, nil
}

// Restore implements capabilities.SnapshotRequests.
func (s *Snapshots) Restore(ctx context.Context, rd store.Reader, snapshot string) ([]changeset.Change, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.ContainsFunc(s.taken, func(d restorePoint) bool { return d.ID == snapshot }) {
		return nil, store.ErrNotFound.New("what", snapshot)
	}
	s.restored = append(s.restored, snapshot)
	return nil, nil
}
