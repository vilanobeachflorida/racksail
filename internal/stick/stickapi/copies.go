package stickapi

import (
	"context"
	"io"
	"mime"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/stick"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// maxCopy is more than a copy of any panel's settings takes: the panel's
// database leaves out what monitoring recorded.
const maxCopy = 256 << 20

// copyType is what browsers and programs take a copy for: a file to keep.
const copyType = "application/octet-stream"

type copiesOutput struct {
	Body struct {
		Copies []usb.PanelCopy `json:"copies" doc:"The copies on the stick, the newest first"`
	}
}

type uploadCopyInput struct {
	api.KeyedParams
	RawBody []byte `contentType:"application/octet-stream"`
}

type restoreCopyInput struct {
	api.KeyedParams
	Body stick.RestoreCopyInput
}

func registerCopies(a huma.API, svc *modules.Services) {
	op := huma.Operation{
		OperationID: "listUSBStickCopies", Method: http.MethodGet, Path: base + "/copies", Tags: tags, Security: api.Protected,
		Summary: "List the copies of the panel's settings on the stick",
		Description: "On a server that runs from a USB stick, reads off the stick which encrypted copies of the panel's settings it has. The stick gets one at most once " +
			"a day, after something changed, once there is a backup key. The newest can bring everything the panel set up back when the pool with the server's data is lost.",
	}
	api.Describe(&op, api.Info{Kind: stick.Kind.Name(), Operation: "copies", Permission: string(PermRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*copiesOutput, error) {
		s, err := service(ctx, svc, PermRead)
		if err != nil {
			return nil, err
		}
		out := &copiesOutput{}
		if out.Body.Copies, err = s.Copies(ctx); out.Body.Copies == nil {
			out.Body.Copies = []usb.PanelCopy{}
		}
		return out, err
	})

	op = huma.Operation{
		OperationID: "downloadUSBStickCopy", Method: http.MethodGet, Path: base + "/copy", Tags: tags, Security: api.Protected,
		Summary: "Download a copy of the panel's settings",
		Description: "On a server that runs from a USB stick, makes a copy of the panel's settings as they are now and sends it as a file: its shares, users, apps and secrets, " +
			"with the server's name, network and login. Only the server's backup key opens it. A new stick takes it and becomes the same server.",
		Responses: map[string]*huma.Response{"200": {Description: "The copy, encrypted with age", Content: map[string]*huma.MediaType{
			copyType: {Schema: &huma.Schema{Type: "string", Format: "binary"}},
		}}},
	}
	api.Describe(&op, api.Info{Kind: stick.Kind.Name(), Operation: "download_copy", Permission: string(PermUpdate), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*huma.StreamResponse, error) {
		s, err := service(ctx, svc, PermUpdate)
		if err != nil {
			return nil, err
		}
		actor, err := api.Actor(ctx)
		if err != nil {
			return nil, err
		}
		f, err := s.MakeCopy(ctx, actor)
		if err != nil {
			return nil, err
		}
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			defer f.Close()
			hc.SetHeader("Content-Type", copyType)
			hc.SetHeader("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}))
			hc.SetHeader("Content-Length", strconv.FormatInt(f.SizeBytes, 10))
			hc.SetHeader("Cache-Control", "no-store")
			if _, err := io.Copy(hc.BodyWriter(), f); err != nil && svc.Log != nil {
				svc.Log.Warn("sending a copy of the panel's settings", "error", err)
			}
		}}, nil
	})

	op = huma.Operation{
		OperationID: "uploadUSBStickCopy", Method: http.MethodPut, Path: base + "/copy", Tags: tags, Security: api.Protected,
		Summary: "Upload a copy of a panel's settings",
		Description: "On a new server that runs from a USB stick, takes a copy of a panel's settings that was downloaded before, as it is, for restoreUSBStickCopy to open. " +
			"The server forgets it once it was restored, and when it restarts.",
		DefaultStatus: http.StatusNoContent, MaxBodyBytes: maxCopy,
	}
	api.Describe(&op, api.Info{Kind: stick.Kind.Name(), Operation: "upload_copy", Permission: string(PermUpdate), Risk: store.RiskLow})
	huma.Register(a, op, func(ctx context.Context, in *uploadCopyInput) (*struct{}, error) {
		s, err := service(ctx, svc, PermUpdate)
		if err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "uploadUSBStickCopy", in.KeyedParams, func() (*struct{}, error) {
			if in.DryRun {
				return &struct{}{}, nil
			}
			return &struct{}{}, s.TakeCopy(ctx, in.RawBody)
		})
	})

	op = huma.Operation{
		OperationID: "restoreUSBStickCopy", Method: http.MethodPost, Path: base + "/restore", Tags: tags, Security: api.Protected,
		Summary: "Bring a panel's settings back from a copy",
		Description: "On a new server that runs from a USB stick, puts the settings of an encrypted copy in the place of this panel's: the newest copy on the stick, or the one " +
			"uploaded last. The panel restarts with the shares, users, apps and sign-ins of the server the copy is from, and the server gets that one's name, network and login. " +
			"Nothing but its pools is set up until its own data has a pool, which use_pool gives it. With dryRun=true it only checks that the key opens the copy.",
		DefaultStatus: http.StatusNoContent,
	}
	api.Describe(&op, api.Info{Kind: stick.Kind.Name(), Operation: "restore_copy", Permission: string(PermUpdate), Risk: store.RiskCritical,
		Destructive: true, StepUp: true})
	huma.Register(a, op, func(ctx context.Context, in *restoreCopyInput) (*struct{}, error) {
		s, err := service(ctx, svc, PermUpdate)
		if err != nil {
			return nil, err
		}
		actor, err := api.Actor(ctx)
		if err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "restoreUSBStickCopy", in.KeyedParams, func() (*struct{}, error) {
			return &struct{}{}, s.RestoreCopy(ctx, actor, in.Body, in.DryRun)
		})
	})
}
