package files

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A file is uploaded from the browser in pieces of uploadPieceBytes, each
// written to the server as it arrives, so a dropped connection loses one
// piece at most and the upload carries on where it was. Finishing it puts
// the pieces together into the account's files as the account's user.
// Pieces wait outside the account's reach, and outside its quota, so an
// upload is held to the room the account and the server have when it
// starts, and one left unfinished is let go and removed: a day after it
// started, or an hour after its last piece arrived, so one nobody carries
// on with, as when its page was closed, soon holds no room.

// uploadPieceBytes is the size of every piece but the last.
const uploadPieceBytes = 8 << 20

// uploadMaxAge is how long an unfinished upload is kept, from when it
// started: sending pieces doesn't make it last longer.
const uploadMaxAge = 24 * time.Hour

// uploadIdle is how long an upload waits for its next piece, or for its
// first: past that it is let go, as past its day.
const uploadIdle = time.Hour

// maxAccountUploads is how many unfinished uploads an account may have at
// once. The file manager sends one file at a time, and cancels an upload
// that fails.
const maxAccountUploads = 4

// diskMeter is the hosting module's meter of the space an account's files
// take, whose limit in the account's plan uploads are held to.
const diskMeter = "hosting.disk"

var (
	// ErrUploadPiece refuses a piece of the wrong size.
	ErrUploadPiece = i18n.Define("files.upload_piece", http.StatusUnprocessableEntity,
		"Piece {index} of the upload has {size, number} bytes, but it takes {want, number}.")
	// ErrTooManyUploads refuses an upload of an account that has as many
	// under way as it may.
	ErrTooManyUploads = i18n.Define("files.too_many_uploads", http.StatusConflict,
		"The account has {count} uploads under way, as many as it may have at once. Let one finish first; one nobody carries on with is let go an hour after its last piece arrived.")
	// ErrUploadQuota refuses an upload the account's quota has no room
	// for.
	ErrUploadQuota = i18n.Define("files.upload_quota", http.StatusInsufficientStorage,
		"{path} takes {size}, and the account's files have only {room} of their disk space left, with what its uploads under way bring.")
	// ErrUploadRoom refuses an upload the server has no room for.
	ErrUploadRoom = i18n.Define("files.upload_room", http.StatusInsufficientStorage,
		"Uploading {path} takes {need} until its pieces are put together, and the server has only {room} to spare beyond what it keeps free for itself.")
)

// Upload is an upload as the server has it.
type Upload struct {
	ID string `json:"id" doc:"The upload"`
	// Path is where the file goes.
	Path       string    `json:"path" doc:"Where the file goes, within the account's files"`
	Size       int64     `json:"size" doc:"The file's size, in bytes"`
	Replace    bool      `json:"replace,omitempty" doc:"Whether it replaces a file that is there"`
	PieceBytes int       `json:"pieceBytes" doc:"The size of every piece but the last, in bytes"`
	Pieces     int       `json:"pieces" doc:"How many pieces the file is sent in"`
	Received   []int     `json:"received" doc:"The pieces the server has, by number from 0"`
	Bytes      int64     `json:"bytes" doc:"How many of the file's bytes the server has"`
	Complete   bool      `json:"complete" doc:"Whether every piece is there"`
	CreatedAt  time.Time `json:"createdAt" doc:"When the upload started"`
	// ExpiresAt is when the upload is let go unless it is finished first.
	ExpiresAt time.Time `json:"expiresAt" doc:"When the upload is let go unless it is finished first: an hour after its last piece arrived, or after it started while it has none, and a day after it started at the latest"`
}

// Uploads are an account's uploads under way.
type Uploads struct {
	Items []*Upload `json:"items" doc:"The account's uploads under way, the oldest first"`
}

// uploadManifest is what the server keeps of an upload beside its pieces.
type uploadManifest struct {
	ID        string    `json:"id"`
	Account   store.ID  `json:"account"`
	Path      string    `json:"path"`
	Size      int64     `json:"size"`
	Replace   bool      `json:"replace,omitempty"`
	Actor     string    `json:"actor"`
	CreatedAt time.Time `json:"createdAt"`
}

func (u uploadManifest) pieces() int {
	return int((u.Size + uploadPieceBytes - 1) / uploadPieceBytes)
}

func (u uploadManifest) pieceSize(i int) int64 {
	if i == u.pieces()-1 {
		return u.Size - int64(i)*uploadPieceBytes
	}
	return uploadPieceBytes
}

func uploadManifestPath(id string) string { return path.Join(UploadDir(id), "upload.json") }

// uploadDeadline is when an upload is let go unless it is finished first:
// uploadIdle after its last piece arrived, or after it started while it
// has none, and uploadMaxAge after it started at the latest.
func uploadDeadline(started, active time.Time) time.Time {
	if active.Before(started) {
		active = started
	}
	end := active.Add(uploadIdle)
	if last := started.Add(uploadMaxAge); last.Before(end) {
		end = last
	}
	return end
}

type uploadOutput struct{ Body *Upload }

type uploadsOutput struct{ Body Uploads }

type filesStartUploadInput struct {
	api.KeyedParams
	AccountParam
	Body struct {
		Path    string `json:"path" maxLength:"4096" doc:"Where the file goes, within the account's files"`
		Size    int64  `json:"size" minimum:"0" doc:"The file's size, in bytes"`
		Replace bool   `json:"replace,omitempty" doc:"Replace a file that is there"`
	}
}

// UploadParams names an upload of an account.
type UploadParams struct {
	AccountParam
	Upload string `path:"upload" maxLength:"32" doc:"The upload"`
}

type uploadChangeInput struct {
	api.KeyedParams
	UploadParams
}

type pieceInput struct {
	api.KeyedParams
	UploadParams
	Index   int    `path:"index" minimum:"0" maximum:"100000" doc:"The piece's number, from 0"`
	RawBody []byte `contentType:"application/octet-stream"`
}

type finishOutput struct{ Body Entry }

// readUpload reads an upload of an account, and which of its pieces the
// server has, answering any other upload, and one let go, as not found.
func (m *Module) readUpload(ctx context.Context, f fileOp, id string) (uploadManifest, *Upload, error) {
	if !uploadIDPattern.MatchString(id) {
		return uploadManifest{}, nil, store.ErrNotFound.New("what", id)
	}
	raw, err := agent.ReadFile.Call(ctx, f.client, agent.ReadFileInput{Path: uploadManifestPath(id), MaxBytes: maxManifest}, agent.CallOptions{})
	if err != nil {
		return uploadManifest{}, nil, store.ErrNotFound.New("what", id)
	}
	var u uploadManifest
	if json.Unmarshal(raw.Content, &u) != nil || u.ID != id || u.Account != f.acct.ID {
		return uploadManifest{}, nil, store.ErrNotFound.New("what", id)
	}
	st, err := uploadStatus(ctx, f, u)
	if err != nil {
		return uploadManifest{}, nil, err
	}
	// An upload let go is as good as removed: it takes no more pieces and
	// holds no room, so nothing keeps it longer.
	if !time.Now().Before(st.ExpiresAt) {
		return uploadManifest{}, nil, store.ErrNotFound.New("what", id)
	}
	return u, st, nil
}

// diskLimit is the most the account's plan lets its files take, and false
// when its plan doesn't limit them, or no plan holds it.
func (m *Module) diskLimit(ctx context.Context, f fileOp) (int64, bool, error) {
	plans, err := capabilities.Plans.Get(m.caps())
	if err != nil {
		return 0, false, nil
	}
	p, has, err := plans.Plan(ctx, f.svc.Store, f.acct.ID)
	if err != nil || !has {
		return 0, false, err
	}
	limit, ok := p.Limits[diskMeter]
	return limit, ok, nil
}

// checkUploadRoom refuses an upload the account has too many of under way;
// one that doesn't fit, beside what its other uploads under way bring once
// finished, in what its files' quota leaves or what its plan's limit on
// their space leaves, as they take it now, whichever is less; and one the
// server has no room for: its pieces and the file they are put together
// into take twice its size until the pieces go, beside what the other
// uploads under way still take. Uploads let go are left out, as they take
// no more pieces, but for those being finished. The caller holds
// m.uploadsMu.
func (m *Module) checkUploadRoom(ctx context.Context, f fileOp, p string, size int64) error {
	planLimit, byPlan, err := m.diskLimit(ctx, f)
	if err != nil {
		return err
	}
	room, err := UploadRoom.Call(ctx, f.client, UploadRoomInput{accountInput: f.input(), Measure: byPlan}, agent.CallOptions{})
	if err != nil {
		return err
	}
	var mine int
	var promised, coming int64
	for _, u := range room.Uploads {
		if !time.Now().Before(uploadDeadline(u.CreatedAt, u.ActiveAt)) && m.finishing[u.ID] == 0 {
			continue
		}
		if u.Account == string(f.acct.ID) {
			mine++
			promised += u.Size
		}
		coming += max(2*u.Size-u.Bytes, 0)
	}
	if mine >= maxAccountUploads {
		return ErrTooManyUploads.New("count", mine)
	}
	limit, limited := room.QuotaBytes, room.QuotaBytes > 0
	if byPlan && (!limited || planLimit < limit) {
		limit, limited = planLimit, true
	}
	if left := limit - room.UsedBytes - promised; limited && size > left {
		return ErrUploadQuota.New("path", p, "size", sizeText(size), "room", sizeText(max(left, 0)))
	}
	if left := room.RoomBytes - coming; room.RoomKnown && 2*size > left {
		return ErrUploadRoom.New("path", p, "need", sizeText(2*size), "room", sizeText(max(left, 0)))
	}
	return nil
}

// sizeText writes a size as people read it.
func sizeText(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 1<<10:
		return fmt.Sprintf("%d KiB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

// uploadStatus says which of an upload's pieces the server has.
func uploadStatus(ctx context.Context, f fileOp, u uploadManifest) (*Upload, error) {
	out := &Upload{ID: u.ID, Path: u.Path, Size: u.Size, Replace: u.Replace, PieceBytes: uploadPieceBytes, Pieces: u.pieces(), Received: []int{}, CreatedAt: u.CreatedAt}
	list, err := agent.ListDir.Call(ctx, f.client, agent.PathInput{Path: UploadDir(u.ID)}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	active := u.CreatedAt
	for _, e := range list.Entries {
		var i int
		if _, err := fmt.Sscanf(path.Base(e.Path), "%06d.part", &i); err != nil || !e.Mode.IsRegular() {
			continue
		}
		if e.ModTime.After(active) {
			active = e.ModTime
		}
		if i < out.Pieces && e.Size == u.pieceSize(i) {
			out.Received = append(out.Received, i)
			out.Bytes += e.Size
		}
	}
	slices.Sort(out.Received)
	out.Complete = len(out.Received) == out.Pieces
	out.ExpiresAt = uploadDeadline(u.CreatedAt, active)
	return out, nil
}

// accountUploads lists an account's uploads under way, the oldest first.
func (m *Module) accountUploads(ctx context.Context, f fileOp) ([]*Upload, error) {
	out := []*Upload{}
	list, err := agent.ListDir.Call(ctx, f.client, agent.PathInput{Path: UploadsDir}, agent.CallOptions{})
	if err != nil {
		if store.ErrNotFound.Is(err) || errors.Is(err, system.ErrNotFound) {
			return out, nil
		}
		return nil, err
	}
	for _, e := range list.Entries {
		id := path.Base(e.Path)
		if !e.IsDir() || !uploadIDPattern.MatchString(id) {
			continue
		}
		_, st, err := m.readUpload(ctx, f, id)
		if store.ErrNotFound.Is(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	slices.SortFunc(out, func(a, b *Upload) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out, nil
}

func (m *Module) registerUploads(a huma.API) {
	op := func(id, method, p, summary, description, operation string, risk store.Risk) huma.Operation {
		o := huma.Operation{OperationID: id, Method: method, Path: api.Prefix + p, Tags: []string{tag}, Security: api.Protected, Summary: summary, Description: description}
		perm := PermWrite
		if risk == store.RiskRead {
			perm = PermRead
		}
		api.Describe(&o, api.Info{Kind: account.Kind.Name(), Operation: operation, Permission: string(perm), Risk: risk})
		return o
	}

	huma.Register(a, op("listFilesUploads", http.MethodGet, "/files/accounts/{account}/uploads", "List an account's uploads under way",
		"Lists the uploads of an account's files that were started and not yet finished, cancelled or let go, with the pieces the server has "+
			"of each, so one left behind, as when its page was closed, can be carried on with or cancelled.", "uploads under way", store.RiskRead),
		func(ctx context.Context, in *AccountParam) (*uploadsOutput, error) {
			f, err := m.begin(ctx, in.Account, PermRead)
			if err != nil {
				return nil, err
			}
			items, err := m.accountUploads(ctx, f)
			if err != nil {
				return nil, err
			}
			return &uploadsOutput{Body: Uploads{Items: items}}, nil
		})

	huma.Register(a, op("startFilesUpload", http.MethodPost, "/files/accounts/{account}/uploads", "Start uploading a file to an account",
		"Starts an upload of a file into an account's files, sent in pieces of 8 MiB with putFilesUploadPiece and put in place with "+
			"finishFilesUpload. An account has at most four uploads under way, and each has to fit in what its files' quota or its plan's "+
			"limit on their space leaves and in the room the server has to spare. An upload is let go an hour after its last piece arrived, "+
			"or after it started while it has none, and a day after it started at the latest, unless it is finished first.", "upload file", store.RiskLow),
		func(ctx context.Context, in *filesStartUploadInput) (*uploadOutput, error) {
			f, err := m.begin(ctx, in.Account, PermWrite)
			if err != nil {
				return nil, err
			}
			p, err := cleanPath("body.path", in.Body.Path)
			if err != nil || p == "" || inTrash(p) {
				return nil, i18n.Invalid(i18n.Field("body.path", ErrBadPath, "path", in.Body.Path))
			}
			if in.Body.Size > maxUpload {
				return nil, i18n.Invalid(i18n.Field("body.size", ErrTooLarge, "path", p, "limit", int64(maxUpload)))
			}
			// Where it goes is checked now, so an upload that can't land isn't
			// sent first.
			if _, err := Stat.Call(ctx, f.client, f.path(parentOf(p)), agent.CallOptions{}); err != nil {
				return nil, err
			}
			if !in.Body.Replace {
				if _, err := Stat.Call(ctx, f.client, f.path(p), agent.CallOptions{}); err == nil {
					return nil, ErrFileExists.New("path", p)
				}
			}
			return api.Keyed(ctx, "startFilesUpload", in.KeyedParams, func() (*uploadOutput, error) {
				// One upload is checked and started at a time, so two at once
				// can't both take the last of the room.
				m.uploadsMu.Lock()
				defer m.uploadsMu.Unlock()
				if err := m.checkUploadRoom(ctx, f, p, in.Body.Size); err != nil {
					return nil, err
				}
				u := uploadManifest{ID: randomHex(16), Account: f.acct.ID, Path: p, Size: in.Body.Size, Replace: in.Body.Replace, Actor: f.actor.String(), CreatedAt: time.Now().UTC()}
				if in.DryRun {
					return &uploadOutput{Body: &Upload{
						ID: u.ID, Path: p, Size: u.Size, Replace: u.Replace, PieceBytes: uploadPieceBytes, Pieces: u.pieces(), Received: []int{},
						CreatedAt: u.CreatedAt, ExpiresAt: uploadDeadline(u.CreatedAt, u.CreatedAt),
					}}, nil
				}
				raw, err := json.Marshal(u)
				if err != nil {
					return nil, err
				}
				steps := []agent.Step{
					agent.EnsureDir.Step(agent.EnsureDirInput{Path: UploadDir(u.ID), Mode: 0o700, Parents: true}),
					WriteUploadManifest.Step(WriteUploadManifestInput{Upload: u.ID, Manifest: raw}),
				}
				if _, err := agent.Execute(ctx, f.client, steps, agent.CallOptions{}, nil); err != nil {
					return nil, err
				}
				out, err := uploadStatus(ctx, f, u)
				if err != nil {
					return nil, err
				}
				return &uploadOutput{Body: out}, nil
			})
		})

	huma.Register(a, op("getFilesUpload", http.MethodGet, "/files/accounts/{account}/uploads/{upload}", "Show an upload",
		"Shows which pieces of an upload the server has, so an upload that was cut off carries on with the rest.", "upload progress", store.RiskRead),
		func(ctx context.Context, in *UploadParams) (*uploadOutput, error) {
			f, err := m.begin(ctx, in.Account, PermRead)
			if err != nil {
				return nil, err
			}
			_, out, err := m.readUpload(ctx, f, in.Upload)
			if err != nil {
				return nil, err
			}
			return &uploadOutput{Body: out}, nil
		})

	put := op("putFilesUploadPiece", http.MethodPut, "/files/accounts/{account}/uploads/{upload}/pieces/{index}", "Send a piece of an upload",
		"Sends one piece of an upload: 8 MiB, or what is left for the last. Sending a piece again replaces it.", "upload piece", store.RiskLow)
	put.MaxBodyBytes = uploadPieceBytes + 1<<10
	huma.Register(a, put, func(ctx context.Context, in *pieceInput) (*uploadOutput, error) {
		f, err := m.begin(ctx, in.Account, PermWrite)
		if err != nil {
			return nil, err
		}
		u, _, err := m.readUpload(ctx, f, in.Upload)
		if err != nil {
			return nil, err
		}
		if in.Index >= u.pieces() {
			return nil, ErrUploadPiece.New("index", in.Index, "size", len(in.RawBody), "want", 0)
		}
		if want := u.pieceSize(in.Index); int64(len(in.RawBody)) != want {
			return nil, ErrUploadPiece.New("index", in.Index, "size", len(in.RawBody), "want", want)
		}
		return api.Keyed(ctx, "putFilesUploadPiece", in.KeyedParams, func() (*uploadOutput, error) {
			if !in.DryRun {
				streamer, ok := f.client.(agent.Streamer)
				if !ok {
					return nil, errors.New("files: the agent can't take uploads")
				}
				if err := streamer.Upload(ctx, agent.UploadInput{Path: UploadPiece(u.ID, in.Index), Mode: 0o600}, bytes.NewReader(in.RawBody)); err != nil {
					return nil, err
				}
			}
			out, err := uploadStatus(ctx, f, u)
			if err != nil {
				return nil, err
			}
			return &uploadOutput{Body: out}, nil
		})
	})

	huma.Register(a, op("finishFilesUpload", http.MethodPost, "/files/accounts/{account}/uploads/{upload}/finish", "Finish an upload",
		"Puts the pieces of an upload together into the account's files as the account's user, once every piece is there, and removes them.",
		"finish upload", store.RiskLow),
		func(ctx context.Context, in *uploadChangeInput) (*finishOutput, error) {
			f, err := m.begin(ctx, in.Account, PermWrite)
			if err != nil {
				return nil, err
			}
			// The upload is marked as being finished before it is read, so it
			// isn't let go while its pieces are put together, however long
			// that takes.
			m.uploadsMu.Lock()
			m.finishing[in.Upload]++
			m.uploadsMu.Unlock()
			defer func() {
				m.uploadsMu.Lock()
				defer m.uploadsMu.Unlock()
				if m.finishing[in.Upload]--; m.finishing[in.Upload] <= 0 {
					delete(m.finishing, in.Upload)
				}
			}()
			u, _, err := m.readUpload(ctx, f, in.Upload)
			if err != nil {
				return nil, err
			}
			return api.Keyed(ctx, "finishFilesUpload", in.KeyedParams, func() (*finishOutput, error) {
				var e Entry
				st, err := uploadStatus(ctx, f, u)
				if err == nil && !st.Complete {
					err = ErrUpload.New("reason", fmt.Sprintf("the server has %d of its %d pieces", len(st.Received), st.Pieces))
				}
				if err == nil {
					e, err = FinishUpload.Call(ctx, f.client, FinishUploadInput{
						accountInput: f.input(), Upload: u.ID, Pieces: u.pieces(), Size: u.Size, Path: u.Path, Replace: u.Replace,
					}, agent.CallOptions{Check: in.DryRun})
				}
				if !in.DryRun {
					m.audit(ctx, f, "files.file.write", "Uploaded "+u.Path, err)
				}
				if err != nil {
					return nil, err
				}
				if !in.DryRun {
					m.counts.uploaded(u.Size)
					m.publish(ctx, events.Event{Type: EventUploaded, Severity: events.SeverityInfo, Scope: store.AccountScope(f.acct.ID), Actor: f.actor,
						Message: u.Path + " was uploaded to " + f.slug() + "."}, FileEvent{Account: f.acct.ID, Paths: []string{u.Path}, Bytes: u.Size})
				}
				return &finishOutput{Body: e}, nil
			})
		})

	huma.Register(a, op("cancelFilesUpload", http.MethodDelete, "/files/accounts/{account}/uploads/{upload}", "Cancel an upload",
		"Removes the pieces of an upload that won't be finished.", "cancel upload", store.RiskLow),
		func(ctx context.Context, in *uploadChangeInput) (*uploadOutput, error) {
			f, err := m.begin(ctx, in.Account, PermWrite)
			if err != nil {
				return nil, err
			}
			u, _, err := m.readUpload(ctx, f, in.Upload)
			if err != nil {
				return nil, err
			}
			return api.Keyed(ctx, "cancelFilesUpload", in.KeyedParams, func() (*uploadOutput, error) {
				out, err := uploadStatus(ctx, f, u)
				if err != nil {
					return nil, err
				}
				if !in.DryRun {
					if _, err := agent.RemovePath.Call(ctx, f.client, agent.RemovePathInput{Path: UploadDir(u.ID), Recursive: true}, agent.CallOptions{}); err != nil {
						return nil, err
					}
				}
				return &uploadOutput{Body: out}, nil
			})
		})
}

// forgetUploads removes the uploads that were let go, on every server
// accounts' files are on: those whose last piece arrived an hour ago, or
// that started an hour ago with none, and those that started a day ago,
// but for those being finished now. An upload's start is when its manifest
// says, and its last piece's arrival when the piece was written; one
// without a manifest to read is aged by its folder's time, which every
// piece written changes.
func (m *Module) forgetUploads(ctx context.Context) {
	svc := m.services()
	if svc == nil {
		return
	}
	for _, c := range serverAgents(ctx, svc) {
		list, err := agent.ListDir.Call(ctx, c, agent.PathInput{Path: UploadsDir}, agent.CallOptions{})
		if err != nil {
			continue
		}
		for _, e := range list.Entries {
			id := path.Base(e.Path)
			if !e.IsDir() || !uploadIDPattern.MatchString(id) {
				continue
			}
			started, active := e.ModTime, e.ModTime
			if raw, err := agent.ReadFile.Call(ctx, c, agent.ReadFileInput{Path: uploadManifestPath(id), MaxBytes: maxManifest}, agent.CallOptions{}); err == nil {
				var u uploadManifest
				if json.Unmarshal(raw.Content, &u) == nil && u.ID == id && !u.CreatedAt.IsZero() {
					started, active = u.CreatedAt, u.CreatedAt
					if pieces, err := agent.ListDir.Call(ctx, c, agent.PathInput{Path: e.Path}, agent.CallOptions{}); err == nil {
						for _, p := range pieces.Entries {
							if p.Mode.IsRegular() && strings.HasSuffix(p.Path, ".part") && p.ModTime.After(active) {
								active = p.ModTime
							}
						}
					}
				}
			}
			if time.Now().Before(uploadDeadline(started, active)) {
				continue
			}
			m.removeUpload(ctx, c, id)
		}
	}
}

// removeUpload removes an upload that was let go, unless it is being
// finished now.
func (m *Module) removeUpload(ctx context.Context, c agent.Client, id string) {
	m.uploadsMu.Lock()
	defer m.uploadsMu.Unlock()
	if m.finishing[id] > 0 {
		return
	}
	if _, err := agent.RemovePath.Call(ctx, c, agent.RemovePathInput{Path: UploadDir(id), Recursive: true}, agent.CallOptions{}); err != nil {
		m.log().Warn("removing an upload that was let go", "upload", id, "error", err)
	}
}
