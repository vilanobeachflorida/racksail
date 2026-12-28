package backups

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

type hostKeyInput struct {
	Host string `query:"host" required:"true" maxLength:"253" doc:"The SFTP server's name or address" example:"backup.example.com"`
	Port int    `query:"port" minimum:"0" maximum:"65535" doc:"Its SSH port; 22 when left out"`
}

// ProvidersOutput lists the providers of destinations.
type ProvidersOutput struct {
	Body struct {
		Providers []Provider `json:"providers" doc:"The providers of destinations, in the order the panel offers them"`
	}
}

// HostKeysOutput is the keys an SSH server answered with.
type HostKeysOutput struct {
	Body HostKeysResult
}

// Standby is a server of the cluster copies can go to.
type Standby struct {
	ID      store.ID `json:"id" doc:"The server"`
	Name    string   `json:"name" doc:"Its name"`
	Address string   `json:"address,omitempty" doc:"Where the other servers reach it"`
	Roles   []string `json:"roles,omitempty" doc:"What it is for"`
	Online  bool     `json:"online" doc:"Whether its agent answers now"`
}

// StandbysOutput lists the servers copies can go to.
type StandbysOutput struct {
	Body struct {
		// Available says the cluster can be reached: the Multi-server module
		// is on.
		Available bool      `json:"available" doc:"Whether the servers of the cluster can be reached, which takes the Multi-server module"`
		Servers   []Standby `json:"servers" doc:"The other servers of the cluster, which copies can go to"`
	}
}

type serverBackupsInput struct {
	api.KeyedParams
	Body ServerSource
}

// ServerBackups are the backups of whole servers at a source.
type ServerBackups struct {
	Backups []ServerBackup `json:"backups" doc:"The backups of whole servers there, newest first; none for a dry run"`
}

// ServerBackupsOutput lists the backups of whole servers at a source: 200
// for a dry run, and 202 once restic was asked.
type ServerBackupsOutput struct {
	Status int
	Body   ServerBackups
}

type serverRestoreInput struct {
	api.KeyedParams
	Body struct {
		Source ServerSource `json:"source" doc:"Where the backups are, with the destination's credentials and the backup key as it was saved"`
		// Snapshot is the backup to restore, as listBackupsServerBackups
		// names it.
		Snapshot string `json:"snapshot" minLength:"8" maxLength:"64" doc:"The backup of the server to restore, as listBackupsServerBackups names it"`
	}
}

// ServerRestore is a whole server's restore that started.
type ServerRestore struct {
	Job      store.ID     `json:"job,omitempty" doc:"The job that restores the panel's state; the panel restarts as the restored one once it is done"`
	Snapshot ServerBackup `json:"snapshot" doc:"The backup it restores"`
}

// ServerRestoreOutput answers restoring a whole server: 200 for a dry
// run, and 202 once its job started.
type ServerRestoreOutput struct {
	Status int
	Body   ServerRestore
}

// answerStatus is what a keyed operation answers with: 200 for a dry run,
// which changes nothing, and 202 once its work started.
func answerStatus(dryRun bool) int {
	if dryRun {
		return http.StatusOK
	}
	return http.StatusAccepted
}

func (m *Module) registerServer(a huma.API, svc *modules.Services) {
	destCreate := auth.KindPermission(Destination.Name(), "create")
	op := huma.Operation{
		OperationID: "scanBackupsHostKey", Method: http.MethodGet, Path: api.Prefix + "/backups/hostkeys", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "Read an SFTP server's host keys",
		Description: "Asks an SSH server for its public keys, with their SHA-256 fingerprints, to compare with what the server's owner says before an " +
			"SFTP destination pins one as its hostKey. It changes nothing.",
	}
	api.Describe(&op, api.Info{Kind: Destination.Name(), Operation: "host-keys", Permission: string(destCreate), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *hostKeyInput) (*HostKeysOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, destCreate, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		host := strings.TrimSpace(in.Host)
		if err := (HostKeyInput{Host: host, Port: in.Port}).Validate(); err != nil {
			return nil, i18n.Invalid(i18n.Field("query.host", i18n.ErrBadValue, "reason", "use the server's name or address"))
		}
		res, err := ScanHostKey.Call(ctx, svc.Agent, HostKeyInput{Host: host, Port: in.Port}, agent.CallOptions{})
		if err != nil {
			return nil, err
		}
		return &HostKeysOutput{Body: res}, nil
	})

	destRead := auth.KindPermission(Destination.Name(), "read")
	op = huma.Operation{
		OperationID: "listBackupsProviders", Method: http.MethodGet, Path: api.Prefix + "/backups/providers", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "List the providers of destinations",
		Description: "The destinations modules and add-ons provide at provide.backup-target, beside the types built in, each with the JSON Schema of " +
			"its settings. A destination of type provider names one; its secret is kept apart and reaches the provider as its secret setting.",
	}
	api.Describe(&op, api.Info{Kind: Destination.Name(), Operation: "providers", Permission: string(destRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *struct{}) (*ProvidersOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, destRead, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		list, err := providersOf(hooksRegistry(svc))
		if err != nil {
			return nil, err
		}
		out := &ProvidersOutput{}
		out.Body.Providers = list
		return out, nil
	})

	replRead := auth.KindPermission(Replication.Name(), "read")
	op = huma.Operation{
		OperationID: "listBackupsStandbys", Method: http.MethodGet, Path: api.Prefix + "/backups/standbys", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "List the servers copies can go to",
		Description: "Lists the other servers of the cluster, which a replication copies this server's subvolumes to, with whether each answers now. " +
			"Without the Multi-server module there are none.",
	}
	api.Describe(&op, api.Info{Kind: Replication.Name(), Operation: "standbys", Permission: string(replRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*StandbysOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, replRead, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		out := &StandbysOutput{}
		out.Body.Servers = []Standby{}
		servers, err := capabilities.Servers.Get(svc.Capabilities)
		if err != nil {
			return out, nil
		}
		list, err := servers.Servers(ctx, svc.Store)
		if err != nil {
			return nil, err
		}
		out.Body.Available = true
		for _, s := range list {
			if s.ID == "" {
				continue
			}
			sb := Standby{ID: s.ID, Name: s.Name, Roles: slices.Clone(s.Roles), Online: s.Online}
			if s.Address.IsValid() {
				sb.Address = s.Address.String()
			}
			out.Body.Servers = append(out.Body.Servers, sb)
		}
		return out, nil
	})

	op = huma.Operation{
		OperationID: "listBackupsServerBackups", Method: http.MethodPost, Path: api.Prefix + "/backups/server/backups", Tags: []string{apiTag},
		Security: api.Protected,
		Summary:  "List the backups of a server to restore",
		Description: "Lists the backups of whole servers at a destination, as the old server had it, with its credentials and the backup key as it " +
			"was saved, newest first: what the installer and the setup wizard offer to restore a server from. It installs restic first when it " +
			"isn't, and keeps none of what it is given. A dry run checks the destination and the key as typed, and reaches nothing.",
		Responses: api.ChangeResponses(a, reflect.TypeFor[ServerBackups](),
			"No backups, once the destination and the key were checked, for a dry run",
			"The backups of whole servers at the destination"),
	}
	api.Describe(&op, api.Info{Kind: Destination.Name(), Operation: "server-backups", Permission: string(PermServerRestore), Risk: store.RiskLow, DryRun: true})
	huma.Register(a, op, func(ctx context.Context, in *serverBackupsInput) (*ServerBackupsOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, PermServerRestore, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "listBackupsServerBackups", in.KeyedParams, func() (*ServerBackupsOutput, error) {
			out := &ServerBackupsOutput{Status: answerStatus(in.DryRun), Body: ServerBackups{Backups: []ServerBackup{}}}
			if in.DryRun {
				if _, err := m.repoFromSource(ctx, svc, in.Body); err != nil {
					return nil, err
				}
				return out, nil
			}
			backups, _, err := m.serverBackups(ctx, svc, in.Body)
			if err != nil {
				return nil, err
			}
			if backups != nil {
				out.Body.Backups = backups
			}
			return out, nil
		})
	})

	op = huma.Operation{
		OperationID: "restoreBackupsServer", Method: http.MethodPost, Path: api.Prefix + "/backups/server/restore", Tags: []string{apiTag},
		Security: api.Protected,
		Summary:  "Restore the whole server from a backup",
		Description: "Restores a server from one of its backups, as the installer does on a newly installed one: the panel's settings, people and " +
			"secrets are brought back and put in place of this panel's, which restarts as the old one. That panel sets up what they describe, and then " +
			"puts the data of the server and its accounts back, each thing from the newest backup until this one that holds it, in restores of their own. " +
			"What this panel had is kept aside. A dry run checks the backup can be reached, installing restic first when it isn't, and restores nothing.",
		Responses: api.ChangeResponses(a, reflect.TypeFor[ServerRestore](),
			"The backup the restore would restore, once it was found, for a dry run",
			"The backup being restored, with the job that restores it"),
	}
	api.Describe(&op, api.Info{Kind: Destination.Name(), Operation: "restore-server", Permission: string(PermServerRestore), Risk: store.RiskCritical,
		DryRun: true, Long: true, Destructive: true, StepUp: true})
	huma.Register(a, op, func(ctx context.Context, in *serverRestoreInput) (*ServerRestoreOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, PermServerRestore, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "restoreBackupsServer", in.KeyedParams, func() (*ServerRestoreOutput, error) {
			return m.startServerRestore(ctx, svc, in.Body.Source, in.Body.Snapshot, in.DryRun)
		})
	})
}

// startServerRestore checks that the backup chosen is there, and unless
// it is a dry run starts the job that restores it.
func (m *Module) startServerRestore(ctx context.Context, svc *modules.Services, src ServerSource, snapshot string, dryRun bool) (*ServerRestoreOutput, error) {
	backups, _, err := m.serverBackups(ctx, svc, src)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(backups, func(b ServerBackup) bool {
		return b.Snapshot == snapshot || len(snapshot) >= 8 && strings.HasPrefix(b.Snapshot, snapshot)
	})
	if i < 0 {
		return nil, ErrServerRestore.New("reason", "there's no backup of a server "+snapshot+" there")
	}
	out := &ServerRestoreOutput{Status: answerStatus(dryRun), Body: ServerRestore{Snapshot: backups[i]}}
	if dryRun {
		return out, nil
	}
	ref, err := m.keepSource(ctx, svc, src)
	if err != nil {
		return nil, err
	}
	actor, _ := api.Actor(ctx)
	job, err := svc.Jobs.Enqueue(ctx, jobServerRestore, serverRestoreArgs{Ref: ref, Snapshot: backups[i].Snapshot}, jobs.Options{
		Title: "Restore the server from its backup of " + backups[i].Time.Format("2006-01-02 15:04"), Actor: actor, Scope: store.ServerScope(),
	})
	if err != nil {
		_ = svc.Secrets.Delete(context.WithoutCancel(ctx), secrets.NewRef(ref, "source"))
		return nil, err
	}
	out.Body.Job = job.ID
	return out, nil
}
