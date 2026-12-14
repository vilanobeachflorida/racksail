package files

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An upload starts once it fits beside the uploads under way, which the
// server lists from their manifests. Checks run side by side, and no agent
// is called while Module.uploadsMu is held, so a check doesn't wait for
// another account's, or for a server that is slow to answer. An upload let
// through is claimed in memory until every check that listed the server's
// uploads before its manifest was written has decided, so two at once
// can't both take the last of the room. Adding up an account's files, as
// its plan's limit on their space needs when no quota of their own counts
// them, takes a while for an account with many files, so it is done once
// for every check that asks meanwhile and kept for measureKeep, along with
// the uploads put in place since; anything else the file manager changes
// in the account's files has them added up again.

// measureKeep is how long what an account's files take, once added up,
// holds for the uploads that start after.
const measureKeep = time.Minute

// measureTimeout bounds adding up an account's files, which every check
// waiting for it shares, so none of them waits longer for an agent that
// doesn't answer.
const measureTimeout = 5 * time.Minute

// uploadBook is what the module keeps in memory of the uploads starting,
// finishing and going now. Module.uploadsMu guards it.
type uploadBook struct {
	// claims are the uploads let through whose manifests a check under way
	// may not have listed, by upload.
	claims map[string]*uploadClaim
	// checks are the checks under way.
	checks map[*uploadCheck]bool
	// epoch counts the manifests written, which orders them against the
	// checks listing the uploads.
	epoch uint64
	// measures are what accounts' files took when last added up, by
	// account.
	measures map[store.ID]*diskMeasure
	// landing are the uploads being put in place, by upload.
	landing map[string]landingUpload
	// removing are the uploads being removed for being let go, which
	// can't be finished meanwhile.
	removing map[string]bool
}

func newUploadBook() uploadBook {
	return uploadBook{
		claims: map[string]*uploadClaim{}, checks: map[*uploadCheck]bool{}, measures: map[store.ID]*diskMeasure{},
		landing: map[string]landingUpload{}, removing: map[string]bool{},
	}
}

// uploadClaim is an upload let through.
type uploadClaim struct {
	server  store.ID
	account store.ID
	size    int64
	// written is the epoch its manifest was written at, zero until then.
	written uint64
}

// uploadCheck is a check of an upload under way, with the epoch it began
// at, before it listed the server's uploads.
type uploadCheck struct{ began uint64 }

// diskMeasure is what an account's files took when they were added up.
type diskMeasure struct {
	server store.ID
	began  time.Time
	// done is closed once used and err are known.
	done chan struct{}
	used int64
	err  error
	// landed are the sizes of the uploads put in place, or being put in
	// place, since it began, by upload: it may have missed them.
	landed map[string]int64
}

// stale reports whether a measure is too old to hold for an upload of an
// account on server. One being taken never is: it is joined instead.
func (d *diskMeasure) stale(server store.ID, now time.Time) bool {
	select {
	case <-d.done:
		return d.err != nil || d.server != server || now.Sub(d.began) >= measureKeep
	default:
		return d.server != server
	}
}

// landingUpload is an upload being put in place.
type landingUpload struct {
	account store.ID
	size    int64
}

// uploadTally counts the uploads under way beside which an upload is
// checked.
type uploadTally struct {
	// mine are the account's, and promised what they bring once finished.
	mine     int
	promised int64
	// coming is what every upload on the server still takes of its room:
	// its pieces still to come and the file they make.
	coming int64
}

func (t *uploadTally) add(mine bool, size, coming int64) {
	if mine {
		t.mine++
		t.promised += size
	}
	t.coming += coming
}

// refuse says why an upload of size bytes to p can't start beside the
// uploads counted, in the room the server reported, while the account's
// files take used bytes and, when byPlan, its plan limits them to
// planLimit.
func (t uploadTally) refuse(p string, size int64, room UploadsRoom, used, planLimit int64, byPlan bool) error {
	if t.mine >= maxAccountUploads {
		return ErrTooManyUploads.New("count", t.mine)
	}
	limit, limited := room.QuotaBytes, room.QuotaBytes > 0
	if byPlan && (!limited || planLimit < limit) {
		limit, limited = planLimit, true
	}
	if left := limit - used - t.promised; limited && size > left {
		return ErrUploadQuota.New("path", p, "size", sizeText(size), "room", sizeText(max(left, 0)))
	}
	if left := room.RoomBytes - t.coming; room.RoomKnown && 2*size > left {
		return ErrUploadRoom.New("path", p, "need", sizeText(2*size), "room", sizeText(max(left, 0)))
	}
	return nil
}

// admitUpload checks that an upload of size bytes to p may start: that the
// account has fewer than maxAccountUploads under way; that it fits, beside
// what its other uploads under way bring once finished, in what its files'
// quota or its plan's limit on their space leaves, whichever is less; and
// that the server has room for it, as its pieces and the file they are put
// together into take twice its size until the pieces go, beside what the
// other uploads under way still take. Uploads let go are left out, as they
// take no more pieces, but for those being finished. Once it may, its room
// is claimed until its manifest is written, which settle is called with
// once tried; nothing is claimed for a dry run.
func (m *Module) admitUpload(ctx context.Context, f fileOp, id, p string, size int64, dryRun bool) (settle func(written bool), err error) {
	planLimit, byPlan, err := m.diskLimit(ctx, f)
	if err != nil {
		return nil, err
	}
	check := m.beginUploadCheck()
	defer m.endUploadCheck(check)
	room, measurable, err := roomOf(ctx, f)
	if err != nil {
		return nil, err
	}
	// What the count, the quota or the server's room refuses is refused
	// before the account's files are added up, which takes longer.
	m.uploadsMu.Lock()
	err = m.tallyUploads(check, f, room).refuse(p, size, room, room.UsedBytes, 0, false)
	m.uploadsMu.Unlock()
	if err != nil {
		return nil, err
	}
	byPlan = byPlan && measurable
	used := room.UsedBytes
	if byPlan && room.QuotaBytes == 0 && room.UsedBytes == 0 {
		if used, err = m.measuredUse(ctx, f); err != nil {
			return nil, err
		}
	}
	m.uploadsMu.Lock()
	defer m.uploadsMu.Unlock()
	// Counted again, as uploads let through meanwhile count too.
	if err := m.tallyUploads(check, f, room).refuse(p, size, room, used, planLimit, byPlan); err != nil {
		return nil, err
	}
	if dryRun {
		return func(bool) {}, nil
	}
	m.uploads.claims[id] = &uploadClaim{server: f.acct.Server, account: f.acct.ID, size: size}
	return func(written bool) { m.settleClaim(id, written) }, nil
}

// tallyUploads counts the uploads under way on the account's server beside
// which an upload is checked: those the server listed, but for those let go
// and not being finished, and those let through that it may not have
// listed. The caller holds m.uploadsMu.
func (m *Module) tallyUploads(check *uploadCheck, f fileOp, room UploadsRoom) uploadTally {
	var t uploadTally
	now := time.Now()
	listed := make(map[string]bool, len(room.Uploads))
	for _, u := range room.Uploads {
		listed[u.ID] = true
		if !now.Before(uploadDeadline(u.CreatedAt, u.ActiveAt)) && m.finishing[u.ID] == 0 {
			continue
		}
		t.add(u.Account == string(f.acct.ID), u.Size, max(2*u.Size-u.Bytes, 0))
	}
	for id, c := range m.uploads.claims {
		// A manifest written before the check began is in what the server
		// listed for it, unless the upload is gone since.
		if listed[id] || c.server != f.acct.Server || c.written != 0 && c.written <= check.began {
			continue
		}
		t.add(c.account == f.acct.ID, c.size, 2*c.size)
	}
	return t
}

func (m *Module) beginUploadCheck() *uploadCheck {
	m.uploadsMu.Lock()
	defer m.uploadsMu.Unlock()
	c := &uploadCheck{began: m.uploads.epoch}
	m.uploads.checks[c] = true
	return c
}

func (m *Module) endUploadCheck(c *uploadCheck) {
	m.uploadsMu.Lock()
	defer m.uploadsMu.Unlock()
	delete(m.uploads.checks, c)
	m.pruneClaims()
}

// settleClaim records that an upload's manifest was written, or drops its
// claim when it wasn't.
func (m *Module) settleClaim(id string, written bool) {
	m.uploadsMu.Lock()
	defer m.uploadsMu.Unlock()
	c := m.uploads.claims[id]
	switch {
	case c == nil:
	case !written:
		delete(m.uploads.claims, id)
	default:
		m.uploads.epoch++
		c.written = m.uploads.epoch
		m.pruneClaims()
	}
}

// pruneClaims drops the claims of uploads whose manifests were written
// before every check under way began, which the server lists for them all.
// The caller holds m.uploadsMu.
func (m *Module) pruneClaims() {
	oldest := m.uploads.epoch
	for c := range m.uploads.checks {
		oldest = min(oldest, c.began)
	}
	for id, c := range m.uploads.claims {
		if c.written != 0 && c.written <= oldest {
			delete(m.uploads.claims, id)
		}
	}
}

// measuredUse is what the account's files take as they were last added up,
// within measureKeep, with the uploads put in place since. Older, they are
// added up again, once for every check that asks meanwhile, and a check
// that gives up waiting leaves the others to it.
func (m *Module) measuredUse(ctx context.Context, f fileOp) (int64, error) {
	now := time.Now()
	m.uploadsMu.Lock()
	d := m.uploads.measures[f.acct.ID]
	if d == nil || d.stale(f.acct.Server, now) {
		for id, old := range m.uploads.measures {
			if old.stale(old.server, now) {
				delete(m.uploads.measures, id)
			}
		}
		d = &diskMeasure{server: f.acct.Server, began: now, done: make(chan struct{}), landed: map[string]int64{}}
		for id, l := range m.uploads.landing {
			if l.account == f.acct.ID {
				d.landed[id] = l.size
			}
		}
		m.uploads.measures[f.acct.ID] = d
		go m.measure(context.WithoutCancel(ctx), f, d)
	}
	m.uploadsMu.Unlock()
	select {
	case <-d.done:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	m.uploadsMu.Lock()
	defer m.uploadsMu.Unlock()
	if d.err != nil {
		return 0, d.err
	}
	used := d.used
	for _, n := range d.landed {
		used += n
	}
	return used, nil
}

// measure adds up what the account's files take, for every check waiting.
func (m *Module) measure(ctx context.Context, f fileOp, d *diskMeasure) {
	ctx, cancel := context.WithTimeout(ctx, measureTimeout)
	defer cancel()
	room, err := UploadRoom.Call(ctx, f.client, UploadRoomInput{accountInput: f.input(), Measure: true}, agent.CallOptions{})
	m.uploadsMu.Lock()
	defer m.uploadsMu.Unlock()
	d.used, d.err = room.UsedBytes, err
	if err != nil && m.uploads.measures[f.acct.ID] == d {
		delete(m.uploads.measures, f.acct.ID)
	}
	close(d.done)
}

// forgetMeasure has the account's files added up again for the next upload,
// as the file manager changed them.
func (m *Module) forgetMeasure(acct store.ID) {
	m.uploadsMu.Lock()
	defer m.uploadsMu.Unlock()
	delete(m.uploads.measures, acct)
}

// land counts an upload being put in place in what its account's files
// take, which the measure kept of them may have been taken before. The
// function it returns is called once that is over, with whether the file
// is in place: when that failed, the file may be there or not, so the
// files are added up again for the next upload.
func (m *Module) land(f fileOp, u uploadManifest) func(placed bool) {
	m.uploadsMu.Lock()
	defer m.uploadsMu.Unlock()
	m.uploads.landing[u.ID] = landingUpload{account: f.acct.ID, size: u.Size}
	if d := m.uploads.measures[f.acct.ID]; d != nil {
		d.landed[u.ID] = u.Size
	}
	return func(placed bool) {
		m.uploadsMu.Lock()
		defer m.uploadsMu.Unlock()
		delete(m.uploads.landing, u.ID)
		if !placed {
			delete(m.uploads.measures, f.acct.ID)
		}
	}
}

// roomOf asks the account's server what room an upload into it has, without
// adding its files up. An agent of an earlier minor version of the agent
// protocol, as a server part way through an upgrade may run, lacks the
// operation, so what it has is read instead: the uploads under way from
// their manifests and the room from the server's metrics. It can't count
// the account's files, so measurable is false then: their quota, should
// they have one, refuses a file that doesn't fit as it is put in place.
func roomOf(ctx context.Context, f fileOp) (room UploadsRoom, measurable bool, err error) {
	room, err = UploadRoom.Call(ctx, f.client, UploadRoomInput{accountInput: f.input()}, agent.CallOptions{})
	if !agent.ErrUnknownOperation.Is(err) {
		return room, true, err
	}
	room = UploadsRoom{Uploads: []PendingUpload{}}
	uploads, err := listUploads(ctx, f.client)
	if err != nil {
		return room, false, err
	}
	for _, u := range uploads {
		if u.read {
			room.Uploads = append(room.Uploads, PendingUpload{
				ID: u.id, Account: string(u.manifest.Account), Size: u.manifest.Size, Bytes: u.bytes, CreatedAt: u.manifest.CreatedAt, ActiveAt: u.active,
			})
		}
	}
	if metrics, err := agent.GetMetrics.Call(ctx, f.client, agent.MetricsInput{}, agent.CallOptions{}); err == nil {
		room.RoomBytes, room.RoomKnown = roomIn(metrics.System.Filesystems, UploadsDir)
	}
	return room, false, nil
}

// writeUpload makes the folder an upload's pieces wait in and writes its
// manifest there. An agent of an earlier minor version of the protocol
// lacks the operation that keeps the manifest out of the drift check, so
// it is written as the releases before wrote it.
func writeUpload(ctx context.Context, f fileOp, u uploadManifest) error {
	raw, err := json.Marshal(u)
	if err != nil {
		return err
	}
	if _, err := agent.EnsureDir.Call(ctx, f.client, agent.EnsureDirInput{Path: UploadDir(u.ID), Mode: 0o700, Parents: true}, agent.CallOptions{}); err != nil {
		return err
	}
	_, err = WriteUploadManifest.Call(ctx, f.client, WriteUploadManifestInput{Upload: u.ID, Manifest: raw}, agent.CallOptions{})
	if agent.ErrUnknownOperation.Is(err) {
		_, err = agent.WriteFile.Call(ctx, f.client, agent.WriteFileInput{Path: uploadManifestPath(u.ID), Content: raw, Mode: 0o600}, agent.CallOptions{})
	}
	return err
}

// serverUpload is an upload a server has a folder of, as the panel reads
// it through the server's agent.
type serverUpload struct {
	id string
	// folder is when the upload's folder last changed.
	folder time.Time
	// read says its manifest was read, and bytes and active are known: what
	// its pieces hold, and when its last piece arrived, or when it started
	// while it has none.
	read     bool
	manifest uploadManifest
	bytes    int64
	active   time.Time
}

// listUploads lists the uploads a server has folders of.
func listUploads(ctx context.Context, c agent.Client) ([]serverUpload, error) {
	list, err := agent.ListDir.Call(ctx, c, agent.PathInput{Path: UploadsDir}, agent.CallOptions{})
	if err != nil {
		if store.ErrNotFound.Is(err) || errors.Is(err, system.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	var out []serverUpload
	for _, e := range list.Entries {
		id := path.Base(e.Path)
		if !e.IsDir() || !uploadIDPattern.MatchString(id) {
			continue
		}
		u := serverUpload{id: id, folder: e.ModTime}
		raw, err := agent.ReadFile.Call(ctx, c, agent.ReadFileInput{Path: uploadManifestPath(id), MaxBytes: maxManifest}, agent.CallOptions{})
		if err == nil && json.Unmarshal(raw.Content, &u.manifest) == nil && u.manifest.ID == id && !u.manifest.CreatedAt.IsZero() {
			u.read, u.active = true, u.manifest.CreatedAt
			if pieces, err := agent.ListDir.Call(ctx, c, agent.PathInput{Path: e.Path}, agent.CallOptions{}); err == nil {
				for _, p := range pieces.Entries {
					if p.Mode.IsRegular() && strings.HasSuffix(p.Path, ".part") {
						u.bytes += p.Size
						if p.ModTime.After(u.active) {
							u.active = p.ModTime
						}
					}
				}
			}
		}
		out = append(out, u)
	}
	return out, nil
}
