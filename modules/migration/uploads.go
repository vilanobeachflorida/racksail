package migration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// The archive of a source read from one is uploaded to its migration in
// pieces of remote.UploadChunkBytes, each kept in the migration's staging
// directory as it arrives, so an upload cut off carries on with the pieces
// it lacks. The status marks the pieces with the archive the settings
// describe, by a digest of its name, size and SHA-256: pieces of another
// archive, or that no status names, go before the first piece of this one.
// The pieces of one migration are written one at a time, each with the
// status it leaves, so pieces sent at once never lose one another. The
// pieces go with the staging directory, when the migration finishes or is
// deleted.

// Errors of uploads.
var (
	ErrNotUploaded = i18n.Define("migration.not_uploaded", http.StatusConflict,
		"This migration's source isn't read from an uploaded archive, so nothing is uploaded to it.")
	ErrUploadChunk = i18n.Define("migration.upload_chunk", http.StatusUnprocessableEntity,
		"Piece {index} of the archive has {size} bytes, and it needs {want}: every piece but the last is 8 MiB.")
	ErrUploadPastEnd = i18n.Define("migration.upload_past_end", http.StatusUnprocessableEntity,
		"The archive has no piece {index}: it goes up in {pieces, plural, one {# piece} other {# pieces}} of up to 8 MiB, numbered from 0.")
	ErrUploadFinished = i18n.Define("migration.upload_finished", http.StatusConflict,
		"The migration is finished, and its staging directory with the upload is gone.")
)

type uploadParams struct {
	ID store.ID `path:"id" doc:"The migration's ID"`
}

type uploadChunkInput struct {
	api.KeyedParams
	ID      store.ID `path:"id" doc:"The migration's ID"`
	Index   int      `path:"index" minimum:"0" maximum:"131072" doc:"The piece's number, from 0"`
	RawBody []byte   `contentType:"application/octet-stream"`
}

// UploadOutput is how the upload to a migration is coming along.
type UploadOutput struct {
	Body *UploadState
}

// uploadArchive marks the pieces of the archive the settings describe, so
// those of another archive, even one of the same size, are never taken for
// them.
func uploadArchive(up *source.UploadSettings) string {
	h := sha256.Sum256([]byte(up.Name + "\x00" + strconv.FormatInt(up.SizeBytes, 10) + "\x00" + up.SHA256))
	return hex.EncodeToString(h[:8])
}

// uploadState is the upload as the agent has it, for the archive the
// settings describe; the SHA-256 the pieces were checked to make stays
// while no piece arrived since.
func uploadState(up *source.UploadSettings, prog remote.UploadProgress, prev *UploadState) *UploadState {
	st := &UploadState{Archive: uploadArchive(up), SizeBytes: up.SizeBytes, ChunkBytes: remote.UploadChunkBytes, Parts: prog.Parts, Bytes: prog.Bytes}
	st.Complete = len(prog.Parts) == remote.PartsOf(up.SizeBytes) && prog.Bytes == up.SizeBytes
	if prev != nil && prev.Archive == st.Archive {
		st.UpdatedAt = prev.UpdatedAt
		if st.Complete && slices.Equal(prev.Parts, st.Parts) {
			st.SHA256 = prev.SHA256
		}
	}
	return st
}

// ours reports whether the pieces in the upload directory are of the
// archive the settings describe, as the status marks them.
func ours(up *source.UploadSettings, st *UploadState) bool {
	return st != nil && st.Archive == uploadArchive(up)
}

// uploadLock serializes the writes of one migration's pieces with the
// status each leaves.
func (m *Module) uploadLock(id store.ID) func() {
	m.mu.Lock()
	if m.uploading == nil {
		m.uploading = map[store.ID]*sync.Mutex{}
	}
	l := m.uploading[id]
	if l == nil {
		l = &sync.Mutex{}
		m.uploading[id] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// uploadOf reads a migration whose source is read from an uploaded archive,
// with the settings of that archive.
func uploadOf(ctx context.Context, svc *modules.Services, id store.ID) (*store.Object[MigrationSpec, MigrationStatus], *source.UploadSettings, error) {
	mig, err := Migration.Get(ctx, svc.Store, id)
	if err != nil {
		return nil, nil, err
	}
	b, ok := source.Lookup(mig.Spec.Source)
	up := mig.Spec.Settings.Upload
	if !ok || b.ReachOf(mig.Spec.Settings) != source.ReachUpload || up == nil {
		return mig, nil, ErrNotUploaded.New()
	}
	if mig.Status.Stage == StageFinished {
		return mig, nil, ErrUploadFinished.New()
	}
	return mig, up, nil
}

// uploadProgress is the upload as the agent has it now. The status is
// brought up to it when it says otherwise, as after a piece written whose
// status wasn't, so a scan and the screens never wait for what is there;
// pieces no status marks as this archive's count as none, and go with the
// next piece.
func (m *Module) uploadProgress(ctx context.Context, id store.ID) (*UploadState, error) {
	svc := m.services()
	defer m.uploadLock(id)()
	mig, up, err := uploadOf(ctx, svc, id)
	if err != nil {
		return nil, err
	}
	if !ours(up, mig.Status.Upload) {
		return uploadState(up, remote.UploadProgress{Parts: []int{}}, nil), nil
	}
	prog, err := remote.UploadStatus.Call(ctx, svc.Agent, remote.UploadStatusInput{Dir: remote.UploadDir(mig.ID)}, agent.CallOptions{Owner: mig.ID})
	if err != nil {
		return nil, err
	}
	st := uploadState(up, prog, mig.Status.Upload)
	prev := mig.Status.Upload
	if prev.Complete != st.Complete || prev.Bytes != st.Bytes || !slices.Equal(prev.Parts, st.Parts) {
		if err := m.setStatus(ctx, mig.ID, func(s *MigrationStatus) {
			if ours(up, s.Upload) {
				s.Upload = uploadState(up, prog, s.Upload)
			}
		}); err != nil {
			return nil, err
		}
	}
	return st, nil
}

// putPiece writes one piece of the archive the settings describe now, and
// the status it leaves.
func (m *Module) putPiece(ctx context.Context, id store.ID, index int, data []byte, dryRun bool) (*UploadState, error) {
	svc := m.services()
	defer m.uploadLock(id)()
	mig, up, err := uploadOf(ctx, svc, id)
	if err != nil {
		return nil, err
	}
	n := remote.PartsOf(up.SizeBytes)
	if index >= n {
		return nil, ErrUploadPastEnd.New("index", index, "pieces", n)
	}
	if want := remote.PartSize(up.SizeBytes, index); int64(len(data)) != want {
		return nil, ErrUploadChunk.New("index", index, "size", len(data), "want", want)
	}
	dir := remote.UploadDir(mig.ID)
	opts := agent.CallOptions{Owner: mig.ID}
	if dryRun {
		if !ours(up, mig.Status.Upload) {
			return uploadState(up, remote.UploadProgress{Parts: []int{}}, nil), nil
		}
		prog, err := remote.UploadStatus.Call(ctx, svc.Agent, remote.UploadStatusInput{Dir: dir}, opts)
		if err != nil {
			return nil, err
		}
		return uploadState(up, prog, mig.Status.Upload), nil
	}
	// Pieces of another archive, uploaded before the settings described
	// this one, or that no status marks, go first.
	if !ours(up, mig.Status.Upload) {
		if _, err := agent.RemovePath.Call(ctx, svc.Agent, agent.RemovePathInput{Path: dir, Recursive: true}, opts); err != nil {
			return nil, err
		}
	}
	prog, err := remote.UploadPart.Call(ctx, svc.Agent, remote.UploadPartInput{Dir: dir, Index: index, Data: data}, opts)
	if err != nil {
		return nil, err
	}
	// A piece sent again may hold something else, so the archive is
	// checked whole again before it is read.
	out := uploadState(up, prog, nil)
	out.UpdatedAt = time.Now().UTC()
	if err := m.setStatus(ctx, mig.ID, func(st *MigrationStatus) { st.Upload = out }); err != nil {
		return nil, err
	}
	return out, nil
}

// registerUploads adds the endpoints archives are uploaded through.
func (m *Module) registerUploads(a huma.API, svc *modules.Services) {
	update := auth.KindPermission(KindMigration, "update")
	read := auth.KindPermission(KindMigration, "read")
	authorize := func(ctx context.Context, id store.ID, perm auth.Permission) error {
		mig, err := Migration.Get(ctx, svc.Store, id)
		if err != nil {
			return err
		}
		return api.Authorize(ctx, svc.Authorizer, perm, auth.Target{Scope: mig.Scope, Object: mig.ID})
	}

	op := huma.Operation{
		OperationID: "getMigrationUpload", Method: http.MethodGet, Path: api.Prefix + "/migration/migrations/{id}/upload", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Show the upload of a migration's archive",
		Description: "Shows which pieces of the archive uploaded to a migration are there, so an upload that was cut off carries on with the rest.",
	}
	api.Describe(&op, api.Info{Kind: KindMigration, Operation: "upload progress", Permission: string(read), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *uploadParams) (*UploadOutput, error) {
		if err := authorize(ctx, in.ID, read); err != nil {
			return nil, err
		}
		st, err := m.uploadProgress(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		return &UploadOutput{Body: st}, nil
	})

	op = huma.Operation{
		OperationID: "putMigrationUploadChunk", Method: http.MethodPut, Path: api.Prefix + "/migration/migrations/{id}/upload/chunks/{index}", Tags: []string{tag}, Security: api.Protected,
		Summary: "Send a piece of a migration's archive",
		Description: "Sends one piece of the archive a migration's source is read from: 8 MiB, or what is left for the last. Sending a piece again " +
			"replaces it, so a piece that was cut off is sent again, and the archive is checked whole again before it is read. Pieces of an " +
			"archive the settings no longer describe are removed with the first piece of the new one. Once every piece is there, scan the migration.",
		MaxBodyBytes: remote.UploadChunkBytes + 1<<10,
	}
	api.Describe(&op, api.Info{Kind: KindMigration, Operation: "upload", Permission: string(update), Risk: store.RiskLow})
	huma.Register(a, op, func(ctx context.Context, in *uploadChunkInput) (*UploadOutput, error) {
		if err := authorize(ctx, in.ID, update); err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "putMigrationUploadChunk", in.KeyedParams, func() (*UploadOutput, error) {
			st, err := m.putPiece(ctx, in.ID, in.Index, in.RawBody, in.DryRun)
			if err != nil {
				return nil, err
			}
			return &UploadOutput{Body: st}, nil
		})
	})
}
