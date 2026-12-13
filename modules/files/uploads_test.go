package files

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// putPiece leaves a piece of an upload where the panel would.
func (e *testEnv) putPiece(t *testing.T, upload string, i int, data []byte) {
	t.Helper()
	if _, err := agent.EnsureDir.Call(ctx, e.Agent, agent.EnsureDirInput{Path: UploadDir(upload), Mode: 0o700, Parents: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := e.Agent.(agent.Streamer).Upload(ctx, agent.UploadInput{Path: UploadPiece(upload, i), Mode: 0o600}, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
}

// An upload replaces a file only once its pieces hold the whole of it:
// with a piece missing, or pieces that hold more or less than it says, the
// file that is there stays as it was and the pieces wait for another try.
func TestUploadsReplaceOnlyWhole(t *testing.T) {
	e := newEnv(t)
	e.put(t, "notes.txt", "the original\n")
	notes := system.AccountDir(e.slug) + "/notes.txt"
	upload := strings.Repeat("ab", 16)
	e.putPiece(t, upload, 0, []byte("new "))
	e.putPiece(t, upload, 1, []byte("notes\n"))
	finish := func(pieces int, size int64) error {
		_, err := FinishUpload.Call(ctx, e.Agent, FinishUploadInput{
			accountInput: accountInput{Account: e.slug}, Upload: upload, Pieces: pieces, Size: size, Path: "notes.txt", Replace: true,
		}, agent.CallOptions{})
		return err
	}
	for _, c := range []struct {
		pieces int
		size   int64
	}{{3, 10}, {2, 11}, {2, 9}} {
		if err := finish(c.pieces, c.size); !ErrUpload.Is(err) {
			t.Errorf("%d pieces of %d bytes: %v", c.pieces, c.size, err)
		}
		if got := e.file(t, notes); got != "the original\n" {
			t.Fatalf("after %d pieces of %d bytes, the file is %q", c.pieces, c.size, got)
		}
	}
	if !e.exists(UploadPiece(upload, 1)) {
		t.Fatal("a failed upload lost its pieces")
	}
	if err := finish(2, 10); err != nil {
		t.Fatal(err)
	}
	if got := e.file(t, notes); got != "new notes\n" || e.exists(UploadDir(upload)) {
		t.Errorf("the file is %q, and the pieces stayed: %v", got, e.exists(UploadDir(upload)))
	}

	// Through the API, an upload is finished only once every piece is there
	// at the size it takes.
	base := e.apiServer(t, e.owner()).URL + "/api/v1/files/accounts/" + string(e.scope.ID)
	var up Upload
	if code := call(t, http.MethodPost, base+"/uploads", map[string]any{"path": "notes.txt", "size": uploadPieceBytes + 3, "replace": true}, &up); code != http.StatusOK {
		t.Fatalf("start = %d", code)
	}
	e.putPiece(t, up.ID, 0, []byte("end"))
	e.putPiece(t, up.ID, 1, bytes.Repeat([]byte("a"), uploadPieceBytes))
	resp, err := http.Post(base+"/uploads/"+up.ID+"/finish", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "has 0 of its 2 pieces") {
		t.Errorf("finishing pieces of the wrong sizes = %d %s", resp.StatusCode, body)
	}
	if got := e.file(t, notes); got != "new notes\n" {
		t.Errorf("the file is %q", got)
	}
}

// Should an upload's pieces change while they are put together, reading
// them fails, so the file written from them is dropped rather than put in
// place short or long.
func TestSizedReader(t *testing.T) {
	for _, c := range []struct {
		in   string
		size int64
		ok   bool
	}{{"exactly", 7, true}, {"", 0, true}, {"short", 6, false}, {"too long", 3, false}, {"x", 0, false}} {
		for name, r := range map[string]func(io.Reader) io.Reader{"bytes": iotest.OneByteReader, "data and end": iotest.DataErrReader} {
			got, err := io.ReadAll(&sizedReader{r: r(strings.NewReader(c.in)), left: c.size})
			if c.ok && (err != nil || string(got) != c.in) || !c.ok && !ErrUpload.Is(err) {
				t.Errorf("%q as %d bytes, read as %s: %q, %v", c.in, c.size, name, got, err)
			}
		}
	}
}

// sendPiece sends a piece of an upload through the API.
func sendPiece(t *testing.T, base, upload string, i int, data []byte) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, base+"/uploads/"+upload+"/pieces/"+strconv.Itoa(i), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// An upload through the file manager leaves nothing behind for the agent
// to report as changed by hand: its manifest goes with its pieces.
func TestUploadsLeaveNoDrift(t *testing.T) {
	e := newEnv(t)
	base := e.apiServer(t, e.owner()).URL + "/api/v1/files/accounts/" + string(e.scope.ID)
	for _, name := range []string{"one.txt", "two.txt"} {
		var up Upload
		if code := call(t, http.MethodPost, base+"/uploads", map[string]any{"path": name, "size": 6}, &up); code != http.StatusOK {
			t.Fatalf("start = %d", code)
		}
		if code := sendPiece(t, base, up.ID, 0, []byte("hello\n")); code != http.StatusOK {
			t.Fatalf("piece = %d", code)
		}
		if code := call(t, http.MethodPost, base+"/uploads/"+up.ID+"/finish", nil, nil); code != http.StatusOK {
			t.Fatalf("finish = %d", code)
		}
	}
	report, err := agent.CheckDrift.Call(ctx, e.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Drift) != 0 {
		t.Errorf("finished uploads left drift: %+v", report.Drift)
	}
}

// An account has a few uploads under way at most, and each has to fit in
// what its files' quota leaves beside its other uploads, and in the room
// the server has for its pieces and the file made of them beside every
// other upload's.
func TestUploadsKeepRoom(t *testing.T) {
	e := newEnv(t)
	start := func(base, name string, size int64) (Upload, int) {
		t.Helper()
		var up Upload
		code := call(t, http.MethodPost, base+"/uploads", map[string]any{"path": name, "size": size}, &up)
		return up, code
	}
	base := e.apiServer(t, e.owner()).URL + "/api/v1/files/accounts/" + string(e.scope.ID)
	room, err := UploadRoom.Call(ctx, e.Agent, UploadRoomInput{accountInput: accountInput{Account: e.slug}}, agent.CallOptions{})
	if err != nil || !room.RoomKnown {
		t.Fatalf("room = %+v, %v", room, err)
	}
	// Big uploads hold twice their size until the server has no room for
	// another.
	big := int64(maxUpload)
	held := int64(0)
	for i := 0; 2*big <= room.RoomBytes-held; i++ {
		if i == maxAccountUploads-1 {
			t.Fatalf("the server has room for %d uploads of %d bytes; the test needs fewer", maxAccountUploads, big)
		}
		if _, code := start(base, "big"+strconv.Itoa(i)+".iso", big); code != http.StatusOK {
			t.Fatalf("big upload %d = %d", i, code)
		}
		held += 2 * big
	}
	if _, code := start(base, "more.iso", big); code != http.StatusInsufficientStorage {
		t.Errorf("an upload beyond the server's room = %d", code)
	}
	for i := int(held / (2 * big)); i < maxAccountUploads; i++ {
		if _, code := start(base, "small"+strconv.Itoa(i)+".txt", 10); code != http.StatusOK {
			t.Fatalf("small upload %d = %d", i, code)
		}
	}
	if _, code := start(base, "one-too-many.txt", 10); code != http.StatusConflict {
		t.Errorf("one upload too many = %d", code)
	}

	// Another account's files have a quota of their own.
	scope, slug := e.account(t)
	dir := system.AccountDir(slug)
	b := e.Machine.Backend()
	info, err := b.Files.Stat(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Files.RemoveAll(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if err := b.Btrfs.CreateSubvolume(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Chown(ctx, dir, system.Owner{User: info.Owner, Group: info.Group}); err != nil {
		t.Fatal(err)
	}
	if err := b.Btrfs.SetQuota(ctx, dir, 10<<20); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.WriteFile(ctx, dir+"/kept.bin", make([]byte, 4<<20), 0o644, system.Owner{User: info.Owner, Group: info.Group}); err != nil {
		t.Fatal(err)
	}
	owner := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "other", Source: auth.SourceUI, SessionID: "s4",
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: scope}}}
	other := e.apiServer(t, owner).URL + "/api/v1/files/accounts/" + string(scope.ID)
	if _, code := start(other, "large.bin", 7<<20); code != http.StatusInsufficientStorage {
		t.Errorf("an upload beyond the quota = %d", code)
	}
	if _, code := start(other, "fits.bin", 5<<20); code != http.StatusOK {
		t.Errorf("an upload within the quota = %d", code)
	}
	if _, code := start(other, "after.bin", 2<<20); code != http.StatusInsufficientStorage {
		t.Errorf("an upload beyond what the quota leaves beside another under way = %d", code)
	}
}

// An upload lasts a day from when it started, however recently a piece of
// it was sent: past that it takes no more pieces, and it is removed.
func TestUploadsLastADay(t *testing.T) {
	e := newEnv(t)
	base := e.apiServer(t, e.owner()).URL + "/api/v1/files/accounts/" + string(e.scope.ID)
	manifest := func(id string, started time.Time) {
		t.Helper()
		raw, err := json.Marshal(uploadManifest{ID: id, Account: e.scope.ID, Path: id + ".txt", Size: 4, Actor: "user:test", CreatedAt: started})
		if err != nil {
			t.Fatal(err)
		}
		e.putPiece(t, id, 0, []byte("abcd"))
		if _, err := agent.WriteFile.Call(ctx, e.Agent, agent.WriteFileInput{Path: uploadManifestPath(id), Content: raw, Mode: 0o600}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	old, recent := strings.Repeat("0a", 16), strings.Repeat("0b", 16)
	manifest(old, time.Now().Add(-uploadMaxAge-time.Hour))
	manifest(recent, time.Now().Add(-time.Hour))
	if code := call(t, http.MethodGet, base+"/uploads/"+old, nil, nil); code != http.StatusNotFound {
		t.Errorf("an upload past its day = %d", code)
	}
	if code := sendPiece(t, base, old, 0, []byte("abcd")); code != http.StatusNotFound {
		t.Errorf("a piece of an upload past its day = %d", code)
	}
	if code := sendPiece(t, base, recent, 0, []byte("abcd")); code != http.StatusOK {
		t.Errorf("a piece of an upload within its day = %d", code)
	}
	e.mod.forgetUploads(ctx)
	if e.exists(UploadDir(old)) {
		t.Error("an upload past its day stayed, as a piece was written to it lately")
	}
	if !e.exists(UploadDir(recent)) {
		t.Error("an upload within its day was removed")
	}
}

// leaveUpload leaves an upload of an account on the server as the panel
// starts one, and its first piece, written at each of pieceAt in turn.
func (e *testEnv) leaveUpload(t *testing.T, id string, acct store.ID, size int64, started time.Time, pieceAt ...time.Time) {
	t.Helper()
	raw, err := json.Marshal(uploadManifest{ID: id, Account: acct, Path: id + ".bin", Size: size, Actor: "user:test", CreatedAt: started})
	if err != nil {
		t.Fatal(err)
	}
	steps := []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: UploadDir(id), Mode: 0o700, Parents: true}),
		WriteUploadManifest.Step(WriteUploadManifestInput{Upload: id, Manifest: raw}),
	}
	if _, err := agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	for _, at := range pieceAt {
		e.putPiece(t, id, 0, make([]byte, min(size, uploadPieceBytes)))
		if err := e.Machine.SetModTime(UploadPiece(id, 0), at); err != nil {
			t.Fatal(err)
		}
	}
}

// An upload nobody carries on with, as when its page was closed, is let go
// an hour after its last piece arrived, or after it started while it has
// none, as one is a day after it started however recently a piece came:
// it holds no room and no place among the account's four, takes no more
// pieces and is removed, unless it is being finished. The account's
// uploads under way are listed, so one left behind can be cancelled.
func TestUploadsNobodyCarriesOnWithAreLetGo(t *testing.T) {
	e := newEnv(t)
	base := e.apiServer(t, e.owner()).URL + "/api/v1/files/accounts/" + string(e.scope.ID)
	var list Uploads
	if code := call(t, http.MethodGet, base+"/uploads", nil, &list); code != http.StatusOK || list.Items == nil || len(list.Items) != 0 {
		t.Fatalf("the uploads of a server that never had one = %d %+v", code, list)
	}
	now := time.Now()
	idle, stale, old := strings.Repeat("1a", 16), strings.Repeat("1b", 16), strings.Repeat("1c", 16)
	going, fresh, finishing := strings.Repeat("1d", 16), strings.Repeat("1e", 16), strings.Repeat("1f", 16)
	e.leaveUpload(t, idle, e.scope.ID, 4, now.Add(-2*time.Hour))
	e.leaveUpload(t, stale, e.scope.ID, 4, now.Add(-3*time.Hour), now.Add(-uploadIdle-time.Minute))
	e.leaveUpload(t, old, e.scope.ID, 4, now.Add(-uploadMaxAge-time.Hour), now.Add(-time.Minute))
	e.leaveUpload(t, going, e.scope.ID, 4, now.Add(-2*time.Hour), now.Add(-10*time.Minute))
	e.leaveUpload(t, fresh, e.scope.ID, 4, now.Add(-10*time.Minute))
	e.leaveUpload(t, finishing, e.scope.ID, 4, now.Add(-2*time.Hour))

	for _, id := range []string{idle, stale, old, finishing} {
		if code := call(t, http.MethodGet, base+"/uploads/"+id, nil, nil); code != http.StatusNotFound {
			t.Errorf("upload %s, let go, = %d", id[:2], code)
		}
		if code := sendPiece(t, base, id, 0, []byte("abcd")); code != http.StatusNotFound {
			t.Errorf("a piece of upload %s, let go, = %d", id[:2], code)
		}
	}
	var up Upload
	if code := call(t, http.MethodGet, base+"/uploads/"+going, nil, &up); code != http.StatusOK {
		t.Fatalf("an upload whose last piece came lately = %d", code)
	}
	if want := now.Add(-10 * time.Minute).Add(uploadIdle); up.ExpiresAt.Sub(want).Abs() > time.Second {
		t.Errorf("an upload whose last piece came 10 minutes ago is let go at %v, not %v", up.ExpiresAt, want)
	}
	if code := call(t, http.MethodGet, base+"/uploads", nil, &list); code != http.StatusOK {
		t.Fatalf("list = %d", code)
	}
	var ids []string
	for _, u := range list.Items {
		ids = append(ids, u.ID)
	}
	if want := []string{going, fresh}; !slices.Equal(ids, want) {
		t.Errorf("the uploads under way are %v, not %v", ids, want)
	}

	// The two under way and two more make four; those let go hold none of
	// the places.
	for i := range 2 {
		if code := call(t, http.MethodPost, base+"/uploads", map[string]any{"path": "new" + strconv.Itoa(i) + ".txt", "size": 4}, nil); code != http.StatusOK {
			t.Fatalf("upload %d beside four let go = %d", i, code)
		}
	}
	if code := call(t, http.MethodPost, base+"/uploads", map[string]any{"path": "fifth.txt", "size": 4}, nil); code != http.StatusConflict {
		t.Errorf("a fifth upload under way = %d", code)
	}
	if code := call(t, http.MethodDelete, base+"/uploads/"+fresh, nil, nil); code != http.StatusOK {
		t.Fatalf("cancelling an upload the list named = %d", code)
	}
	if code := call(t, http.MethodPost, base+"/uploads", map[string]any{"path": "fifth.txt", "size": 4}, nil); code != http.StatusOK {
		t.Errorf("an upload once one was cancelled = %d", code)
	}

	// One being finished stays, and holds its place, however long ago its
	// last piece came.
	e.mod.uploadsMu.Lock()
	e.mod.finishing[finishing]++
	e.mod.uploadsMu.Unlock()
	if code := call(t, http.MethodPost, base+"/uploads", map[string]any{"path": "sixth.txt", "size": 4}, nil); code != http.StatusConflict {
		t.Errorf("an upload beside four under way, one of them being finished = %d", code)
	}
	e.mod.forgetUploads(ctx)
	for id, kept := range map[string]bool{idle: false, stale: false, old: false, going: true, finishing: true} {
		if e.exists(UploadDir(id)) != kept {
			t.Errorf("upload %s: kept %v, want %v", id[:2], !kept, kept)
		}
	}
	e.mod.uploadsMu.Lock()
	delete(e.mod.finishing, finishing)
	e.mod.uploadsMu.Unlock()
	e.mod.forgetUploads(ctx)
	if e.exists(UploadDir(finishing)) {
		t.Error("an upload let go stayed once nobody was finishing it")
	}
}

// An account whose plan limits its files' space, which the filesystem
// doesn't enforce, as no quota of their own holds them, uploads only what
// fits in what the plan leaves, as its files take it now, beside its other
// uploads under way; where a quota holds them too, the less of the two.
func TestUploadsKeepToThePlan(t *testing.T) {
	e := newEnv(t)
	start := func(base, name string, size int64) (Upload, int) {
		t.Helper()
		var up Upload
		code := call(t, http.MethodPost, base+"/uploads", map[string]any{"path": name, "size": size}, &up)
		return up, code
	}
	base := e.apiServer(t, e.owner()).URL + "/api/v1/files/accounts/" + string(e.scope.ID)
	plan := func(acct store.ID, limits map[string]int64) {
		e.plans.Put(acct, capabilities.AccountPlan{ID: store.NewID("plan"), Name: "Small", Limits: limits})
	}
	plan(e.scope.ID, map[string]int64{diskMeter: 10 << 20})
	e.mkdir(t, "kept")
	e.put(t, "kept/one.bin", strings.Repeat("a", 3<<20))
	e.put(t, "kept/two.bin", strings.Repeat("b", 1<<20))
	if _, code := start(base, "large.bin", 7<<20); code != http.StatusInsufficientStorage {
		t.Errorf("an upload beyond what the plan leaves = %d", code)
	}
	fits, code := start(base, "fits.bin", 5<<20)
	if code != http.StatusOK {
		t.Fatalf("an upload within what the plan leaves = %d", code)
	}
	if _, code := start(base, "after.bin", 2<<20); code != http.StatusInsufficientStorage {
		t.Errorf("an upload beyond what the plan leaves beside another under way = %d", code)
	}
	if code := call(t, http.MethodDelete, base+"/uploads/"+fits.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("cancel = %d", code)
	}
	if _, code := start(base, "after.bin", 2<<20); code != http.StatusOK {
		t.Errorf("an upload once the other was cancelled = %d", code)
	}
	plan(e.scope.ID, map[string]int64{"web.sites": 1})
	if _, code := start(base, "large.bin", 7<<20); code != http.StatusOK {
		t.Errorf("an upload of an account whose plan leaves its space alone = %d", code)
	}
	e.plans.Remove(e.scope.ID)
	if _, code := start(base, "larger.bin", 9<<20); code != http.StatusOK {
		t.Errorf("an upload of an account on no plan = %d", code)
	}

	// Files with a quota of their own, larger than the plan's limit.
	scope, slug := e.account(t)
	dir := system.AccountDir(slug)
	b := e.Machine.Backend()
	info, err := b.Files.Stat(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Files.RemoveAll(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if err := b.Btrfs.CreateSubvolume(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Chown(ctx, dir, system.Owner{User: info.Owner, Group: info.Group}); err != nil {
		t.Fatal(err)
	}
	if err := b.Btrfs.SetQuota(ctx, dir, 100<<20); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.WriteFile(ctx, dir+"/kept.bin", make([]byte, 4<<20), 0o644, system.Owner{User: info.Owner, Group: info.Group}); err != nil {
		t.Fatal(err)
	}
	plan(scope.ID, map[string]int64{diskMeter: 10 << 20})
	owner := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "other", Source: auth.SourceUI, SessionID: "s5",
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: scope}}}
	other := e.apiServer(t, owner).URL + "/api/v1/files/accounts/" + string(scope.ID)
	if _, code := start(other, "large.bin", 7<<20); code != http.StatusInsufficientStorage {
		t.Errorf("an upload within the quota but beyond what the plan leaves = %d", code)
	}
	if _, code := start(other, "fits.bin", 6<<20); code != http.StatusOK {
		t.Errorf("an upload within both = %d", code)
	}
}

// Manifests of uploads aren't in what the drift check compares with the
// machine: those builds before this one left there, of uploads long gone,
// go when the agent starts, and those of uploads started now never get
// there, so an upload's folder removed by hand reports nothing.
func TestUploadManifestsStayOutOfTheDriftCheck(t *testing.T) {
	e := newEnv(t)
	drift := func() []agent.Drift {
		t.Helper()
		report, err := agent.CheckDrift.Call(ctx, e.Agent, agent.Empty{}, agent.CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return report.Drift
	}
	gone := strings.Repeat("2a", 16)
	raw, err := json.Marshal(uploadManifest{ID: gone, Account: e.scope.ID, Path: "gone.bin", Size: 4, Actor: "user:test", CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	steps := []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: UploadDir(gone), Mode: 0o700, Parents: true}),
		agent.WriteFile.Step(agent.WriteFileInput{Path: uploadManifestPath(gone), Content: raw, Mode: 0o600}),
	}
	if _, err := agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	b := e.Machine.Backend()
	if err := b.Files.RemoveAll(ctx, UploadDir(gone)); err != nil {
		t.Fatal(err)
	}
	if got := drift(); len(got) != 1 || got[0].Target != uploadManifestPath(gone) {
		t.Fatalf("an earlier build's manifest, its upload gone, reports %+v", got)
	}
	env := &agent.Env{System: b, Runtime: e.Agent.(*agent.Local).Runtime()}
	if err := forgetUploadManifests(ctx, env); err != nil {
		t.Fatal(err)
	}
	if got := drift(); len(got) != 0 {
		t.Errorf("once the agent started, the drift check reports %+v", got)
	}

	base := e.apiServer(t, e.owner()).URL + "/api/v1/files/accounts/" + string(e.scope.ID)
	var up Upload
	if code := call(t, http.MethodPost, base+"/uploads", map[string]any{"path": "new.bin", "size": 4}, &up); code != http.StatusOK {
		t.Fatalf("start = %d", code)
	}
	if err := b.Files.RemoveAll(ctx, UploadDir(up.ID)); err != nil {
		t.Fatal(err)
	}
	if got := drift(); len(got) != 0 {
		t.Errorf("an upload's folder removed by hand reports %+v", got)
	}
}
