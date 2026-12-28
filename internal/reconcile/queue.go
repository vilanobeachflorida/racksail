package reconcile

import (
	"container/heap"
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// ResyncInterval is how often the panel reconciles everything. The resync
// puts back what drifted on the machine and carries out changes whose apply
// job never ran.
const ResyncInterval = 15 * time.Minute

// Run works the reconcile queue until ctx is done. It reconciles at once the
// resources whose latest generation hasn't been carried out, then every
// resource; afterwards it retries failed reconciles with a growing wait,
// reconciles what Enqueue and ReportDrift add, and reconciles everything
// again every interval. The panel runs it in the background from the moment
// it starts.
func (r *Runner) Run(ctx context.Context, interval time.Duration) {
	r.queue.setRunning(true)
	defer r.queue.setRunning(false)
	var wg sync.WaitGroup
	for range r.workers() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.work(ctx)
		}()
	}
	if r.Rebuilding != nil {
		r.Rebuilding(ctx)
	}
	if r.Rebuilt != nil {
		r.SetUp(ctx, TurnModules)
		// The rest comes in no order, so some of it fails until what it
		// needs is there, as a database does until its server runs. The
		// queue tries that again, and it is news only if it still fails
		// once everything had its turn, at the resync that follows.
		r.queue.hush(true)
		r.SetUp(ctx, TurnRest)
		r.queue.hush(false)
		if ctx.Err() == nil {
			r.Rebuilt()
		}
	}
	updated := r.Updated
	if updated != nil {
		r.sweep(ctx, reasonUpdate)
	} else {
		r.sweep(ctx, reasonResync)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		case <-ticker.C:
			if updated != nil {
				updated()
				updated = nil
			}
			r.sweep(ctx, reasonResync)
		}
	}
}

// SetUp carries out every resource of this server whose turn it is, and
// returns once each was tried. What that changes is no drift: the server
// started without any of it. A resource that fails is tried again later, as
// after any failure.
func (r *Runner) SetUp(ctx context.Context, turn Turn) {
	ids := make(chan store.ID)
	var wg sync.WaitGroup
	for range r.workers() {
		wg.Go(func() {
			for id := range ids {
				if err := r.reconcile(ctx, id, nil, true, false); err != nil && ctx.Err() == nil {
					r.log().Warn("setting a resource up again after the server started", "resource", id, "error", err)
				}
			}
		})
	}
	defer wg.Wait()
	defer close(ids)
	for _, kind := range r.Registry.Kinds() {
		rec, ok := r.Registry.For(kind)
		if !ok {
			continue
		}
		q := store.Query{Kind: kind, IncludeDeleted: true, Limit: store.MaxLimit}
		for {
			page, err := r.Store.List(ctx, q)
			if err != nil {
				if ctx.Err() == nil {
					r.log().Warn("setting everything up again after the server started: listing resources", "kind", kind, "error", err)
				}
				break
			}
			for _, res := range page.Items {
				// What is on the other servers of a cluster is still there.
				if res.Server == "" && turnOf(rec, res) == turn {
					ids <- res.ID
				}
			}
			if page.Next == "" {
				break
			}
			q.Cursor = page.Next
		}
	}
}

// sweep queues every resource for a reason, unfinished ones first.
func (r *Runner) sweep(ctx context.Context, why string) {
	now := r.now()
	for _, q := range []store.Query{{Unreconciled: true}, {IncludeDeleted: true}} {
		reason := why
		if q.Unreconciled {
			reason = "unfinished"
		}
		err := r.eachResource(ctx, q, func(id store.ID) { r.queue.push(id, now, reason) })
		if err != nil && ctx.Err() == nil {
			r.log().Warn("the resync couldn't list every resource; it tries again at the next pass", "error", err)
		}
	}
	r.stats.resyncs.Add(1)
}

// work reconciles queued resources as they come due.
func (r *Runner) work(ctx context.Context) {
	for {
		item := r.queue.next(ctx, r.now)
		if item == nil {
			return
		}
		err := r.reconcile(ctx, item.id, nil, true, item.drift)
		r.queue.finished()
		if err != nil && ctx.Err() == nil {
			r.log().Debug("a queued reconcile failed", "resource", item.id, "reason", item.reason, "error", err)
		}
	}
}

// Enqueue asks for a resource to be reconciled as soon as there is room,
// for example because something it depends on changed. It does nothing
// until Run is going. What such a reconcile changes on the machine is what
// it was asked for, not drift, unless the reason is a drift report's.
func (r *Runner) Enqueue(id store.ID, reason string) {
	r.queue.push(id, r.now(), reason)
}

// LookAgain has a resource looked at as the resync does, but sooner than
// that comes round: once after has passed, as while something runs on the
// machine and the resource's status shows how far it is. It does nothing
// until Run is going.
func (r *Runner) LookAgain(id store.ID, after time.Duration) {
	r.queue.push(id, r.now().Add(after), reasonResync)
}

// The reasons a reconcile looks for drift for: the periodic resync and a
// report that the machine changed. A resource that was ready should then
// need nothing, so whatever its plan changes had drifted. Any other reason,
// such as something the resource depends on changing or an update of
// Racksail, comes with changes of its own.
const (
	reasonResync = "resync"
	reasonDrift  = "drift"
	reasonUpdate = "update"
)

func findsDrift(reason string) bool { return reason == reasonResync || reason == reasonDrift }

// DriftReport is what the agent saw change on the machine, for one
// resource.
type DriftReport struct {
	Resource store.ID
	// Changes say what differs, such as a file that was edited by hand.
	Changes []string
}

// ReportDrift records that the machine no longer matches a resource: its
// Drifted condition turns true and <kind>.drifted is published. The resource
// is then reconciled as soon as there is room, which puts it back.
func (r *Runner) ReportDrift(ctx context.Context, report DriftReport) error {
	unlock, err := r.locks.lock(ctx, report.Resource)
	if err != nil {
		return err
	}
	res, err := r.Store.Get(ctx, report.Resource)
	if err != nil {
		unlock()
		return err
	}
	if res.Deleted() {
		unlock()
		return nil
	}
	message := "The server no longer matches these settings."
	if len(report.Changes) > 0 {
		message = "Changed on the server: " + strings.Join(report.Changes, ", ") + "."
	}
	err = r.writeCommon(ctx, res, func(st *store.Status) {
		st.SetCondition(store.Condition{
			Type: ConditionDrifted, Status: store.ConditionTrue, Reason: "ReportedByAgent",
			Message: message, ObservedGeneration: res.Generation,
		}, r.now())
	})
	unlock()
	if err != nil {
		return err
	}
	r.stats.drift.Add(1)
	r.publish(ctx, res, events.Event{Type: res.Kind + ".drifted", Severity: events.SeverityWarning, Message: message},
		events.Drift{Source: "agent", Changes: report.Changes})
	r.Enqueue(res.ID, reasonDrift)
	return nil
}

// settle records how a reconcile ended. A reconcile the queue started that
// failed is retried with a growing wait while Run is going, and the first
// failure in a row is published, since no change set reports it. A change
// set's job reports its own failures, and what it didn't carry out, as when
// it was canceled, waits for the next change, drift report or resync.
//
// quiet says that it began while failures weren't published. It may have
// failed for want of something that is there by now.
func (r *Runner) settle(ctx context.Context, res *store.Resource, err error, background, quiet bool) {
	if err == nil {
		r.queue.succeeded(res.ID)
		return
	}
	if !background || errors.Is(err, context.Canceled) || errors.Is(err, ErrNoReconciler) || store.ErrNotFound.Is(err) {
		return
	}
	failures := r.queue.failed(res.ID)
	if failures <= r.maxRetries() {
		r.queue.retry(res.ID, r.now().Add(r.backoff(failures)))
	} else if failures == r.maxRetries()+1 {
		r.log().Warn("a resource keeps failing; it is tried again at the next change, drift report or resync",
			"resource", res.ID, "kind", res.Kind, "failures", failures)
	}
	if !quiet && r.queue.tell(res.ID) {
		r.publish(ctx, res, events.Event{Type: res.Kind + ".failed", Severity: events.SeverityError, Message: i18n.From(err).Message}, nil)
	}
}

func (r *Runner) maxRetries() int {
	if r.MaxRetries > 0 {
		return r.MaxRetries
	}
	return 8
}

// backoff is the wait before retrying after the given number of failures in
// a row, with a little jitter so resources that failed together don't all
// retry at the same moment.
func (r *Runner) backoff(failures int) time.Duration {
	base, most := r.Backoff, r.MaxBackoff
	if base <= 0 {
		base = 5 * time.Second
	}
	if most <= 0 {
		most = 10 * time.Minute
	}
	d := base
	for i := 1; i < failures && d < most; i++ {
		d *= 2
	}
	d = min(d, most)
	return d + time.Duration(rand.Int64N(int64(d)/10+1))
}

// Failures returns how many reconciles of a resource failed in a row.
func (r *Runner) Failures(id store.ID) int {
	r.queue.mu.Lock()
	defer r.queue.mu.Unlock()
	return r.queue.failures[id]
}

// workQueue holds the resources waiting to be reconciled, each once, in the
// order they come due.
type workQueue struct {
	mu       sync.Mutex
	items    map[store.ID]*queued
	order    queuedHeap
	failures map[store.ID]int
	// told holds those whose failure was published, and while hushed none
	// is.
	told    map[store.ID]bool
	hushed  bool
	seq     int64
	running bool
	// taken counts the resources workers took off the queue and aren't
	// done with: waiting their turn, being reconciled or having a retry
	// queued.
	taken int
	wake  chan struct{}
}

type queued struct {
	id     store.ID
	due    time.Time
	reason string
	// drift says the reconcile looks for drift: every reason it was
	// queued for does, so one that makes the changes a dependency asked
	// for isn't taken for drift because a resync queued it too.
	drift bool
	seq   int64
	index int
}

func (q *workQueue) init() {
	if q.items == nil {
		q.items = map[store.ID]*queued{}
		q.failures = map[store.ID]int{}
		q.told = map[store.ID]bool{}
		q.wake = make(chan struct{}, 1)
	}
}

func (q *workQueue) setRunning(running bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.init()
	q.running = running
}

func (q *workQueue) isRunning() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.running
}

// counts returns how many resources are queued, how many of them aren't
// due until after now, how many failed their last reconciles, and how many
// workers took up and aren't done with.
func (q *workQueue) counts(now time.Time) (queued, waiting, retrying, taken int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, item := range q.order {
		if item.due.After(now) {
			waiting++
		}
	}
	return len(q.items), waiting, len(q.failures), q.taken
}

// push queues a resource for due, or moves it up when it is already queued
// for later. Nothing is queued while the queue isn't running.
func (q *workQueue) push(id store.ID, due time.Time, reason string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.init()
	if !q.running {
		return
	}
	if it, ok := q.items[id]; ok {
		if due.Before(it.due) {
			it.due, it.reason = due, reason
			heap.Fix(&q.order, it.index)
		}
		it.drift = it.drift && findsDrift(reason)
	} else {
		q.seq++
		it := &queued{id: id, due: due, reason: reason, drift: findsDrift(reason), seq: q.seq}
		q.items[id] = it
		heap.Push(&q.order, it)
	}
	q.signal()
}

// retry queues a resource again after a failure.
func (q *workQueue) retry(id store.ID, due time.Time) { q.push(id, due, "retry") }

func (q *workQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// next waits for a queued resource to come due and takes it off the queue.
// It returns nil when ctx is done.
func (q *workQueue) next(ctx context.Context, now func() time.Time) *queued {
	for {
		q.mu.Lock()
		q.init()
		wait := time.Hour
		var item *queued
		if len(q.order) > 0 {
			if top := q.order[0]; !top.due.After(now()) {
				item = heap.Pop(&q.order).(*queued)
				delete(q.items, item.id)
				q.taken++
				// Another worker may take the next one.
				if len(q.order) > 0 && !q.order[0].due.After(now()) {
					q.signal()
				}
			} else {
				wait = top.due.Sub(now())
			}
		}
		wake := q.wake
		q.mu.Unlock()
		if item != nil {
			return item
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// finished tells the queue a worker is done with a resource it took.
func (q *workQueue) finished() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.taken--
}

// failed counts a failure in a row and returns how many there are now.
func (q *workQueue) failed(id store.ID) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.init()
	q.failures[id]++
	return q.failures[id]
}

// hush keeps failures from being published, or no longer does.
func (q *workQueue) hush(on bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.hushed = on
}

// hushes reports whether failures aren't published now.
func (q *workQueue) hushes() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.hushed
}

// tell reports whether to publish a resource's failure, as the first in a
// row is, and notes that it was.
func (q *workQueue) tell(id store.ID) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.init()
	if q.hushed || q.told[id] {
		return false
	}
	q.told[id] = true
	return true
}

func (q *workQueue) succeeded(id store.ID) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.failures, id)
	delete(q.told, id)
}

// forget drops a resource that no longer exists.
func (q *workQueue) forget(id store.ID) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.failures, id)
	delete(q.told, id)
	if it, ok := q.items[id]; ok {
		heap.Remove(&q.order, it.index)
		delete(q.items, id)
	}
}

// queuedHeap orders queued resources by when they come due, then by when
// they were queued.
type queuedHeap []*queued

func (h queuedHeap) Len() int { return len(h) }

func (h queuedHeap) Less(i, j int) bool {
	if !h[i].due.Equal(h[j].due) {
		return h[i].due.Before(h[j].due)
	}
	return h[i].seq < h[j].seq
}

func (h queuedHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}

func (h *queuedHeap) Push(x any) {
	it := x.(*queued)
	it.index = len(*h)
	*h = append(*h, it)
}

func (h *queuedHeap) Pop() any {
	old := *h
	it := old[len(old)-1]
	*h = old[:len(old)-1]
	it.index = -1
	return it
}
