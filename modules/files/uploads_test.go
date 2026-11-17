package files

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/vilanobeachflorida/racksail/internal/agent"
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
