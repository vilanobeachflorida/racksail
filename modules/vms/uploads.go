package vms

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An ISO image is uploaded from the browser in pieces of uploadChunkBytes,
// each written to the server as it arrives, so a dropped connection loses
// one piece at most and the upload carries on where it was. The pieces are
// put together when the vms.iso resource that names the upload is applied.
// A disk image or a backup to make machines from is uploaded the same way,
// for import, and put together in its owner's imports directory when the
// upload is kept.

// maxUploadBytes bounds one ISO image.
const maxUploadBytes = agent.MaxMediaBytes

// Upload is an upload as the server has it.
type Upload struct {
	ID         string      `json:"id" doc:"The upload, which the ISO image's source names once every piece is there"`
	Name       string      `json:"name" doc:"The file's name" example:"Win11_24H2_English_x64.iso"`
	SizeBytes  int64       `json:"sizeBytes" doc:"The file's size, in bytes"`
	SHA256     string      `json:"sha256,omitempty" doc:"The file's SHA-256, checked when the pieces are put together"`
	ChunkBytes int         `json:"chunkBytes" doc:"The size of every piece but the last, in bytes"`
	Chunks     int         `json:"chunks" doc:"How many pieces the file is sent in"`
	Received   []int       `json:"received" doc:"The pieces the server has, by number from 0"`
	Bytes      int64       `json:"bytes" doc:"How many of the file's bytes the server has"`
	Complete   bool        `json:"complete" doc:"Whether every piece is there"`
	Scope      store.Scope `json:"scope" doc:"Whose library the image goes to"`
	For        string      `json:"for,omitempty" enum:"iso,import," doc:"What the file is for: an ISO image of the library, or import for a disk image or backup to make machines from"`
	CreatedAt  time.Time   `json:"createdAt" doc:"When the upload started"`
}

// uploadManifest is what the server keeps of an upload beside its pieces.
type uploadManifest struct {
	ID        string      `json:"id"`
	Name      string      `json:"name"`
	SizeBytes int64       `json:"sizeBytes"`
	SHA256    string      `json:"sha256,omitempty"`
	Scope     store.Scope `json:"scope"`
	For       string      `json:"for,omitempty"`
	Actor     string      `json:"actor"`
	CreatedAt time.Time   `json:"createdAt"`
}

func (u uploadManifest) chunks() int {
	return int((u.SizeBytes + uploadChunkBytes - 1) / uploadChunkBytes)
}

// chunkSize is the size piece i must have.
func (u uploadManifest) chunkSize(i int) int64 {
	if i == u.chunks()-1 {
		return u.SizeBytes - int64(i)*uploadChunkBytes
	}
	return uploadChunkBytes
}

func manifestPath(id string) string { return path.Join(agent.UploadDir(id), "upload.json") }

// readUpload reads an upload's manifest, answering a missing one as not
// found.
func readUpload(ctx context.Context, svc *modules.Services, id string) (uploadManifest, error) {
	if !agent.ValidUpload(id) {
		return uploadManifest{}, store.ErrNotFound.New("what", id)
	}
	raw, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: manifestPath(id), MaxBytes: 64 << 10}, agent.CallOptions{})
	if err != nil {
		return uploadManifest{}, store.ErrNotFound.New("what", id)
	}
	var u uploadManifest
	if err := json.Unmarshal(raw.Content, &u); err != nil || u.ID != id {
		return uploadManifest{}, store.ErrNotFound.New("what", id)
	}
	return u, nil
}

// uploadStatus says which of an upload's pieces the server has.
func uploadStatus(ctx context.Context, svc *modules.Services, u uploadManifest) (*Upload, error) {
	out := &Upload{
		ID: u.ID, Name: u.Name, SizeBytes: u.SizeBytes, SHA256: u.SHA256, ChunkBytes: uploadChunkBytes, Chunks: u.chunks(),
		Received: []int{}, Scope: u.Scope, For: u.For, CreatedAt: u.CreatedAt,
	}
	list, err := agent.ListDir.Call(ctx, svc.Agent, agent.PathInput{Path: agent.UploadDir(u.ID)}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	for _, e := range list.Entries {
		i, ok := agent.ParseUploadChunk(path.Base(e.Path))
		if ok && i < out.Chunks && e.Size == u.chunkSize(i) {
			out.Received = append(out.Received, i)
			out.Bytes += e.Size
		}
	}
	slices.Sort(out.Received)
	out.Complete = len(out.Received) == out.Chunks
	return out, nil
}

// UploadOutput is an upload.
type UploadOutput struct {
	Body *Upload
}

type startUploadInput struct {
	api.KeyedParams
	OwnerParam
	Body struct {
		Name      string `json:"name" minLength:"5" maxLength:"124" doc:"The file's name, ending in .iso, or for import in the extension of a disk image or a backup" example:"Win11_24H2_English_x64.iso"`
		SizeBytes int64  `json:"sizeBytes" minimum:"1" doc:"The file's size, in bytes"`
		SHA256    string `json:"sha256,omitempty" pattern:"^([0-9a-f]{64})?$" doc:"The file's SHA-256, checked once every piece is there"`
		For       string `json:"for,omitempty" enum:"iso,import," doc:"What the file is for: iso, the default, for the ISO library, or import for a disk image or backup to make machines from, kept in the owner's imports directory with keepVmsUpload"`
	}
}

// importNamePattern is what a disk image or backup uploaded for import may
// be called: a name of its own, in the extension of an image or a backup.
var importNamePattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,110}\.(img|raw|qcow2|qcow|vmdk|vdi|vhdx|tar\.gz|tar\.xz|tar\.zst|tgz)$`)

// KeepOutput is where a file kept from an upload went.
type KeepOutput struct {
	Body struct {
		Path      string `json:"path" doc:"Where the file is on the server, for a machine's source"`
		SizeBytes int64  `json:"sizeBytes" doc:"The file's size, in bytes"`
		SHA256    string `json:"sha256,omitempty" doc:"The file's SHA-256"`
	}
}

// importPerm is what keeping an upload to make machines from takes.
var importPerm = auth.KindPermission("vms.machine", "create")

// UploadParams names an upload of an owner.
type UploadParams struct {
	OwnerParam
	Upload string `path:"upload" maxLength:"40" doc:"The upload"`
}

type uploadChangeInput struct {
	api.KeyedParams
	UploadParams
}

type chunkInput struct {
	api.KeyedParams
	UploadParams
	Index   int    `path:"index" minimum:"0" maximum:"100000" doc:"The piece's number, from 0"`
	RawBody []byte `contentType:"application/octet-stream"`
}

// uploadPerm is what uploading to a library takes: adding images to it.
var uploadPerm = auth.KindPermission("vms.iso", "create")

// ownUpload reads an upload of the scope asked about, which the caller
// may add images to; any other is answered as not found.
func ownUpload(ctx context.Context, svc *modules.Services, in UploadParams) (uploadManifest, error) {
	scope, err := in.scope()
	if err != nil {
		return uploadManifest{}, err
	}
	if err := api.Authorize(ctx, svc.Authorizer, uploadPerm, auth.Target{Scope: scope}); err != nil {
		return uploadManifest{}, err
	}
	u, err := readUpload(ctx, svc, in.Upload)
	if err != nil {
		return uploadManifest{}, err
	}
	if u.Scope != scope {
		return uploadManifest{}, store.ErrNotFound.New("what", in.Upload)
	}
	return u, nil
}

func (m *Module) registerUploads(a huma.API, svc *modules.Services) {
	start := huma.Operation{
		OperationID: "startVmsUpload", Method: http.MethodPost, Path: api.Prefix + "/vms/uploads", Tags: []string{tag}, Security: api.Protected,
		Summary: "Start uploading an ISO image",
		Description: "Starts an upload of an ISO image to the library, sent in pieces of 8 MiB with putVmsUploadChunk. Once every piece is there, " +
			"create the vms.iso resource with the upload as its source; the pieces are put together and checked then. An upload left unfinished " +
			"is removed after a day.",
	}
	api.Describe(&start, api.Info{Kind: ISO.Name(), Operation: "upload", Permission: string(uploadPerm), Risk: store.RiskLow})
	huma.Register(a, start, func(ctx context.Context, in *startUploadInput) (*UploadOutput, error) {
		scope, err := in.scope()
		if err != nil {
			return nil, err
		}
		if err := api.Authorize(ctx, svc.Authorizer, uploadPerm, auth.Target{Scope: scope}); err != nil {
			return nil, err
		}
		var fields []i18n.FieldError
		switch {
		case in.Body.For == "import":
			if err := api.Authorize(ctx, svc.Authorizer, importPerm, auth.Target{Scope: scope}); err != nil {
				return nil, err
			}
			if !importNamePattern.MatchString(in.Body.Name) {
				fields = append(fields, i18n.Field("body.name", i18n.ErrBadValue, "reason", "use letters, digits, dots, dashes and underscores, ending in .img, .qcow2, .vmdk, .vdi, .vhdx or .tar.gz"))
			}
		case !isoNamePattern.MatchString(in.Body.Name):
			fields = append(fields, i18n.Field("body.name", i18n.ErrBadValue, "reason", "use letters, digits, dots, dashes, spaces and brackets, ending in .iso"))
		}
		if in.Body.SizeBytes > maxUploadBytes {
			fields = append(fields, i18n.Field("body.sizeBytes", i18n.ErrBadValue, "reason", "an image takes up to 64 GiB"))
		}
		if len(fields) > 0 {
			return nil, i18n.Invalid(fields...)
		}
		actor, err := api.Actor(ctx)
		if err != nil {
			return nil, err
		}
		if err := checkUploadRoom(ctx, svc, scope, in.Body.SizeBytes); err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "startVmsUpload", in.KeyedParams, func() (*UploadOutput, error) {
			id := newUploadID()
			u := uploadManifest{ID: id, Name: in.Body.Name, SizeBytes: in.Body.SizeBytes, SHA256: in.Body.SHA256, Scope: scope, For: in.Body.For, Actor: actor.String(), CreatedAt: time.Now().UTC()}
			if in.DryRun {
				return &UploadOutput{Body: &Upload{ID: id, Name: u.Name, SizeBytes: u.SizeBytes, SHA256: u.SHA256, ChunkBytes: uploadChunkBytes, Chunks: u.chunks(), Received: []int{}, Scope: scope, For: u.For, CreatedAt: u.CreatedAt}}, nil
			}
			raw, err := json.Marshal(u)
			if err != nil {
				return nil, err
			}
			steps := []agent.Step{
				agent.EnsureDir.Step(agent.EnsureDirInput{Path: agent.UploadDir(id), Mode: 0o700, Parents: true}),
				agent.WriteFile.Step(agent.WriteFileInput{Path: manifestPath(id), Content: raw, Mode: 0o600}),
			}
			if _, err := agent.Execute(ctx, svc.Agent, steps, agent.CallOptions{}, nil); err != nil {
				return nil, err
			}
			m.publish(ctx, events.Event{
				Type: EventUploadStarted, Severity: events.SeverityInfo, Kind: ISO.Name(), Scope: scope, Actor: actor,
				Message: "Started uploading " + u.Name + ".",
			})
			out, err := uploadStatus(ctx, svc, u)
			if err != nil {
				return nil, err
			}
			return &UploadOutput{Body: out}, nil
		})
	})

	get := huma.Operation{
		OperationID: "getVmsUpload", Method: http.MethodGet, Path: api.Prefix + "/vms/uploads/{upload}", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Show an upload",
		Description: "Shows which pieces of an upload the server has, so an upload that was cut off carries on with the rest.",
	}
	api.Describe(&get, api.Info{Kind: ISO.Name(), Operation: "progress", Permission: string(uploadPerm), Risk: store.RiskRead})
	huma.Register(a, get, func(ctx context.Context, in *UploadParams) (*UploadOutput, error) {
		u, err := ownUpload(ctx, svc, *in)
		if err != nil {
			return nil, err
		}
		out, err := uploadStatus(ctx, svc, u)
		if err != nil {
			return nil, err
		}
		return &UploadOutput{Body: out}, nil
	})

	put := huma.Operation{
		OperationID: "putVmsUploadChunk", Method: http.MethodPut, Path: api.Prefix + "/vms/uploads/{upload}/chunks/{index}", Tags: []string{tag}, Security: api.Protected,
		Summary: "Send a piece of an upload",
		Description: "Sends one piece of an upload: 8 MiB, or what is left for the last. Sending a piece again replaces it, so a piece that was " +
			"cut off is sent again.",
		MaxBodyBytes: uploadChunkBytes + 1<<10,
	}
	api.Describe(&put, api.Info{Kind: ISO.Name(), Operation: "upload piece", Permission: string(uploadPerm), Risk: store.RiskLow})
	huma.Register(a, put, func(ctx context.Context, in *chunkInput) (*UploadOutput, error) {
		u, err := ownUpload(ctx, svc, in.UploadParams)
		if err != nil {
			return nil, err
		}
		if in.Index >= u.chunks() {
			return nil, ErrUploadChunk.New("index", in.Index, "size", len(in.RawBody), "want", 0)
		}
		if want := u.chunkSize(in.Index); int64(len(in.RawBody)) != want {
			return nil, ErrUploadChunk.New("index", in.Index, "size", len(in.RawBody), "want", want)
		}
		return api.Keyed(ctx, "putVmsUploadChunk", in.KeyedParams, func() (*UploadOutput, error) {
			if !in.DryRun {
				streamer, ok := svc.Agent.(agent.Streamer)
				if !ok {
					return nil, errors.New("vms: the agent can't take uploads")
				}
				err := streamer.Upload(ctx, agent.UploadInput{Path: agent.UploadChunk(u.ID, in.Index), Mode: 0o600}, bytes.NewReader(in.RawBody))
				if err != nil {
					return nil, err
				}
			}
			out, err := uploadStatus(ctx, svc, u)
			if err != nil {
				return nil, err
			}
			return &UploadOutput{Body: out}, nil
		})
	})

	keep := huma.Operation{
		OperationID: "keepVmsUpload", Method: http.MethodPost, Path: api.Prefix + "/vms/uploads/{upload}/keep", Tags: []string{tag}, Security: api.Protected,
		Summary: "Keep an upload to make machines from",
		Description: "Puts the pieces of a finished upload for import together into a file in its owner's imports directory, " +
			"/srv/racksail/vms/imports for the server's and /srv/racksail/vms/imports/<account id> for an account's, where machines are made from " +
			"disk images and backups, checks it and removes the pieces. A file of that name that is there already is left as it is.",
	}
	api.Describe(&keep, api.Info{Kind: Machine.Name(), Operation: "keep upload", Permission: string(importPerm), Risk: store.RiskLow})
	huma.Register(a, keep, func(ctx context.Context, in *uploadChangeInput) (*KeepOutput, error) {
		u, err := ownUpload(ctx, svc, in.UploadParams)
		if err != nil {
			return nil, err
		}
		if err := api.Authorize(ctx, svc.Authorizer, importPerm, auth.Target{Scope: u.Scope}); err != nil {
			return nil, err
		}
		if u.For != "import" {
			return nil, i18n.Invalid(i18n.Field("upload", i18n.ErrBadValue, "reason", "the upload is an ISO image; add it to the library instead"))
		}
		status, err := uploadStatus(ctx, svc, u)
		if err != nil {
			return nil, err
		}
		if !status.Complete {
			return nil, i18n.Invalid(i18n.Field("upload", i18n.ErrBadValue, "reason", "send every piece first"))
		}
		dir := importsDirOf(u.Scope)
		dest := path.Join(dir, u.Name)
		if info, err := agent.StatPath.Call(ctx, svc.Agent, agent.PathInput{Path: dest}, agent.CallOptions{}); err != nil {
			return nil, err
		} else if info.Exists {
			return nil, store.ErrExists.New("what", dest)
		}
		return api.Keyed(ctx, "keepVmsUpload", in.KeyedParams, func() (*KeepOutput, error) {
			out := &KeepOutput{}
			out.Body.Path, out.Body.SizeBytes, out.Body.SHA256 = dest, u.SizeBytes, u.SHA256
			if in.DryRun {
				return out, nil
			}
			steps := []agent.Step{
				agent.EnsureDir.Step(agent.EnsureDirInput{Path: dir, Mode: 0o700, Parents: true}),
				agent.AssembleUpload.Step(agent.AssembleInput{Upload: u.ID, Chunks: u.chunks(), SizeBytes: u.SizeBytes, SHA256: u.SHA256, Path: dest}),
			}
			results, err := agent.Execute(ctx, svc.Agent, steps, agent.CallOptions{}, nil)
			if err != nil {
				return nil, err
			}
			var media agent.MediaOutput
			if len(results) == len(steps) && json.Unmarshal(results[1].Output, &media) == nil && media.SHA256 != "" {
				out.Body.SHA256 = media.SHA256
			}
			return out, nil
		})
	})

	cancel := huma.Operation{
		OperationID: "cancelVmsUpload", Method: http.MethodDelete, Path: api.Prefix + "/vms/uploads/{upload}", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Give up an upload",
		Description: "Gives up an upload and removes the pieces the server has.",
	}
	api.Describe(&cancel, api.Info{Kind: ISO.Name(), Operation: "abandon", Permission: string(uploadPerm), Risk: store.RiskLow})
	huma.Register(a, cancel, func(ctx context.Context, in *uploadChangeInput) (*struct{}, error) {
		if _, err := ownUpload(ctx, svc, in.UploadParams); err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "cancelVmsUpload", in.KeyedParams, func() (*struct{}, error) {
			if in.DryRun {
				return &struct{}{}, nil
			}
			_, err := agent.RemovePath.Call(ctx, svc.Agent, agent.RemovePathInput{Path: agent.UploadDir(in.Upload), Recursive: true}, agent.CallOptions{})
			return &struct{}{}, err
		})
	})
}

// newUploadID makes an upload's ID: 24 random hexadecimal digits.
func newUploadID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// cleanUploads removes the uploads that were started more than a day ago
// and never put together.
func cleanUploads(ctx context.Context, svc *modules.Services, now time.Time) {
	if svc == nil || svc.Agent == nil {
		return
	}
	dir := path.Join(system.VirtDir, "uploads")
	list, err := agent.ListDir.Call(ctx, svc.Agent, agent.PathInput{Path: dir}, agent.CallOptions{})
	if err != nil {
		return
	}
	for _, e := range list.Entries {
		id := path.Base(e.Path)
		if !e.Mode.IsDir() || !agent.ValidUpload(id) {
			continue
		}
		u, err := readUpload(ctx, svc, id)
		started := u.CreatedAt
		if err != nil {
			started = e.ModTime
		}
		if now.Sub(started) < uploadMaxAge {
			continue
		}
		if _, err := agent.RemovePath.Call(ctx, svc.Agent, agent.RemovePathInput{Path: agent.UploadDir(id), Recursive: true}, agent.CallOptions{}); err != nil && svc.Log != nil {
			svc.Log.Warn("removing an upload that was given up", "upload", id, "error", err)
		}
	}
}
