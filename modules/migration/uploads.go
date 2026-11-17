package migration

import (
	"context"
	"net/http"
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
// it lacks. The pieces go with the staging directory, when the migration
// finishes or is deleted.

// Errors of uploads.
var (
	ErrNotUploaded = i18n.Define("migration.not_uploaded", http.StatusConflict,
		"This migration's source isn't read from an uploaded archive, so nothing is uploaded to it.")
	ErrUploadChunk = i18n.Define("migration.upload_chunk", http.StatusUnprocessableEntity,
		"Piece {index} of the archive has {size} bytes, and it needs {want}: every piece but the last is 8 MiB.")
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

// uploadState is the upload as the agent has it, for the archive the
// settings describe.
func uploadState(up *source.UploadSettings, prog remote.UploadProgress, prev *UploadState) *UploadState {
	st := &UploadState{SizeBytes: up.SizeBytes, ChunkBytes: remote.UploadChunkBytes, Parts: prog.Parts, Bytes: prog.Bytes, UpdatedAt: time.Now().UTC()}
	if prev != nil && prev.SizeBytes == up.SizeBytes {
		st.SHA256 = prev.SHA256
	}
	n := remote.PartsOf(up.SizeBytes)
	st.Complete = len(prog.Parts) == n && prog.Bytes == up.SizeBytes
	if !st.Complete {
		st.SHA256 = ""
	}
	return st
}

// registerUploads adds the endpoints archives are uploaded through.
func (m *Module) registerUploads(a huma.API, svc *modules.Services) {
	update := auth.KindPermission(KindMigration, "update")
	read := auth.KindPermission(KindMigration, "read")
	own := func(ctx context.Context, id store.ID, perm auth.Permission) (*store.Object[MigrationSpec, MigrationStatus], *source.UploadSettings, error) {
		mig, err := Migration.Get(ctx, svc.Store, id)
		if err != nil {
			return nil, nil, err
		}
		if err := api.Authorize(ctx, svc.Authorizer, perm, auth.Target{Scope: mig.Scope, Object: mig.ID}); err != nil {
			return nil, nil, err
		}
		b, ok := source.Lookup(mig.Spec.Source)
		up := mig.Spec.Settings.Upload
		if !ok || b.ReachOf(mig.Spec.Settings) != source.ReachUpload || up == nil {
			return nil, nil, ErrNotUploaded.New()
		}
		return mig, up, nil
	}

	op := huma.Operation{
		OperationID: "getMigrationUpload", Method: http.MethodGet, Path: api.Prefix + "/migration/migrations/{id}/upload", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Show the upload of a migration's archive",
		Description: "Shows which pieces of the archive uploaded to a migration are there, so an upload that was cut off carries on with the rest.",
	}
	api.Describe(&op, api.Info{Kind: KindMigration, Operation: "upload progress", Permission: string(read), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *uploadParams) (*UploadOutput, error) {
		mig, up, err := own(ctx, in.ID, read)
		if err != nil {
			return nil, err
		}
		if mig.Status.Stage == StageFinished {
			return nil, ErrUploadFinished.New()
		}
		prog, err := remote.UploadStatus.Call(ctx, svc.Agent, remote.UploadStatusInput{Dir: remote.UploadDir(mig.ID)}, agent.CallOptions{Owner: mig.ID})
		if err != nil {
			return nil, err
		}
		return &UploadOutput{Body: uploadState(up, prog, mig.Status.Upload)}, nil
	})

	op = huma.Operation{
		OperationID: "putMigrationUploadChunk", Method: http.MethodPut, Path: api.Prefix + "/migration/migrations/{id}/upload/chunks/{index}", Tags: []string{tag}, Security: api.Protected,
		Summary: "Send a piece of a migration's archive",
		Description: "Sends one piece of the archive a migration's source is read from: 8 MiB, or what is left for the last. Sending a piece again " +
			"replaces it, so a piece that was cut off is sent again. Once every piece is there, scan the migration; the pieces are checked then.",
		MaxBodyBytes: remote.UploadChunkBytes + 1<<10,
	}
	api.Describe(&op, api.Info{Kind: KindMigration, Operation: "upload", Permission: string(update), Risk: store.RiskLow})
	huma.Register(a, op, func(ctx context.Context, in *uploadChunkInput) (*UploadOutput, error) {
		mig, up, err := own(ctx, in.ID, update)
		if err != nil {
			return nil, err
		}
		if mig.Status.Stage == StageFinished {
			return nil, ErrUploadFinished.New()
		}
		n := remote.PartsOf(up.SizeBytes)
		if in.Index >= n {
			return nil, ErrUploadChunk.New("index", in.Index, "size", len(in.RawBody), "want", 0)
		}
		if want := remote.PartSize(up.SizeBytes, in.Index); int64(len(in.RawBody)) != want {
			return nil, ErrUploadChunk.New("index", in.Index, "size", len(in.RawBody), "want", want)
		}
		return api.Keyed(ctx, "putMigrationUploadChunk", in.KeyedParams, func() (*UploadOutput, error) {
			dir := remote.UploadDir(mig.ID)
			opts := agent.CallOptions{Owner: mig.ID}
			if in.DryRun {
				prog, err := remote.UploadStatus.Call(ctx, svc.Agent, remote.UploadStatusInput{Dir: dir}, opts)
				if err != nil {
					return nil, err
				}
				return &UploadOutput{Body: uploadState(up, prog, mig.Status.Upload)}, nil
			}
			// Pieces of another archive, uploaded before the settings
			// described this one, go first.
			if prev := mig.Status.Upload; prev != nil && prev.SizeBytes != up.SizeBytes {
				if _, err := agent.RemovePath.Call(ctx, svc.Agent, agent.RemovePathInput{Path: dir, Recursive: true}, opts); err != nil {
					return nil, err
				}
			}
			prog, err := remote.UploadPart.Call(ctx, svc.Agent, remote.UploadPartInput{Dir: dir, Index: in.Index, Data: in.RawBody}, opts)
			if err != nil {
				return nil, err
			}
			var out *UploadState
			if err := m.setStatus(ctx, mig.ID, func(st *MigrationStatus) {
				out = uploadState(up, prog, st.Upload)
				st.Upload = out
			}); err != nil {
				return nil, err
			}
			return &UploadOutput{Body: out}, nil
		})
	})
}
