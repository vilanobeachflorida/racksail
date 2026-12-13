package files

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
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
