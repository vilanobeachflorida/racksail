package migration

import (
	"context"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

const tag = "Migration"

// SourceInfo is a kind of server migrations import from.
type SourceInfo struct {
	Name        string `json:"name" doc:"What a migration's settings name it by" example:"cwp"`
	Title       string `json:"title" doc:"What it is called"`
	Description string `json:"description" doc:"What it brings over"`
	// Reach is its default reach, the first of Reaches: addon for an
	// add-on's importer, which takes the settings its add-on describes.
	Reach string `json:"reach" enum:"ssh,upload,download,api,mounted,addon" doc:"How the source is reached when the settings don't choose: the first of its reaches"`
	// Reaches are the ways it can be reached, its default first; the
	// settings of a migration choose one with the block of that name.
	Reaches []string `json:"reaches" doc:"The ways the source can be reached, its default first: over SSH, from an uploaded archive, from an archive fetched over HTTPS, through its HTTPS API, from a directory mounted on this server, or as its add-on says"`
	// Fields are its own settings, in the settings' options.
	Fields []source.Field `json:"fields,omitempty" doc:"Its own settings, kept in the settings' options; secret ones go to the migration's secrets"`
	// Mapping says people choose what comes over on a mapping screen.
	Mapping bool   `json:"mapping,omitempty" doc:"Whether people map what comes over by hand"`
	Owner   string `json:"owner,omitempty" doc:"The add-on that provides it, for an add-on's importer"`
}

// sourceInfo describes a source the module comes with.
func sourceInfo(s source.Source) SourceInfo {
	info := SourceInfo{Name: s.Name, Title: s.Title, Description: s.Description, Reach: string(s.Reaches[0]), Mapping: s.Mapping, Fields: s.Fields}
	for _, r := range s.Reaches {
		info.Reaches = append(info.Reaches, string(r))
	}
	return info
}

// SourcesOutput lists the sources.
type SourcesOutput struct {
	Body struct {
		Sources []SourceInfo `json:"sources" doc:"The kinds of servers migrations import from"`
	}
}

type hostKeysInput struct {
	api.KeyedParams
	Body struct {
		Host string `json:"host" minLength:"1" maxLength:"253" doc:"The server's name or address" example:"old.example.com"`
		Port int    `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"Its SSH port; 22 when left out"`
	}
}

// HostKeysOutput are a server's SSH host keys.
type HostKeysOutput struct {
	Body struct {
		Address netip.Addr       `json:"address" doc:"The address the server was reached at"`
		Keys    []remote.HostKey `json:"keys" doc:"The host keys it answered with; confirm the fingerprint its owner sees with ssh-keygen -l before using one"`
	}
}

type importInput struct {
	api.ChangeParams
	ID   store.ID `path:"id" doc:"The migration's ID"`
	Body struct {
		Accounts []string `json:"accounts,omitempty" maxItems:"5000" doc:"The source's accounts to import now, by their names there; every chosen account that isn't imported yet when left out"`
	}
}

// RegisterAPI implements modules.APIProvider.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	m.bind(svc)
	read := auth.KindPermission(KindMigration, "read")
	create := auth.KindPermission(KindMigration, "create")
	update := auth.KindPermission(KindMigration, "update")
	m.registerUploads(a, svc)

	op := huma.Operation{
		OperationID: "listMigrationSources", Method: http.MethodGet, Path: api.Prefix + "/migration/sources", Tags: []string{tag}, Security: api.Protected,
		Summary: "List the kinds of servers migrations import from",
		Description: "Lists the sources the migration module comes with, such as CentOS Web Panel and any server over SSH, and the importers add-ons provide, " +
			"with the ways each is reached and its own settings, from which a migration's settings are made.",
	}
	api.Describe(&op, api.Info{Kind: KindMigration, Operation: "sources", Permission: string(read), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*SourcesOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, read, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		out := &SourcesOutput{}
		for _, s := range source.All() {
			out.Body.Sources = append(out.Body.Sources, sourceInfo(s))
		}
		if svc.Hooks != nil && svc.Hooks.Registry != nil {
			for _, reg := range svc.Hooks.Registry.Providers(hooks.ProvideImporter) {
				if _, builtin := source.Lookup(reg.Provider.Name); builtin {
					continue
				}
				out.Body.Sources = append(out.Body.Sources, SourceInfo{Name: reg.Provider.Name, Title: reg.Provider.Title,
					Description: reg.Provider.Description, Reach: string(source.ReachAddon), Reaches: []string{string(source.ReachAddon)}, Owner: strings.TrimPrefix(reg.Owner, "addon:")})
			}
		}
		slices.SortStableFunc(out.Body.Sources, func(x, y SourceInfo) int { return strings.Compare(x.Title, y.Title) })
		return out, nil
	})

	op = huma.Operation{
		OperationID: "lookUpMigrationHostKeys", Method: http.MethodPost, Path: api.Prefix + "/migration/host-keys", Tags: []string{tag}, Security: api.Protected,
		Summary: "Look up a server's SSH host keys",
		Description: "Asks a server for its SSH host keys and answers with their fingerprints, for the person starting a migration to compare " +
			"with what the server's owner sees, before the migration pins one. Nothing on either server changes.",
	}
	api.Describe(&op, api.Info{Kind: KindMigration, Operation: "host_keys", Permission: string(create), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *hostKeysInput) (*HostKeysOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, create, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "lookUpMigrationHostKeys", in.KeyedParams, func() (*HostKeysOutput, error) {
			out := &HostKeysOutput{}
			if in.DryRun {
				out.Body.Keys = []remote.HostKey{}
				return out, nil
			}
			addr, keys, err := remote.LookupHostKeys(ctx, svc.Agent, in.Body.Host, in.Body.Port, m.resolve)
			if err != nil {
				return nil, ErrUnreachable.New("host", in.Body.Host, "reason", err.Error())
			}
			out.Body.Address, out.Body.Keys = addr, keys
			return out, nil
		})
	})

	op = huma.Operation{
		OperationID: "importMigrationAccounts", Method: http.MethodPost, Path: api.Prefix + "/migration/migrations/{id}/import", Tags: []string{tag}, Security: api.Protected,
		Summary: "Import a migration's accounts",
		Description: "Makes the migration's chosen accounts here with their plans, sites, databases, mailboxes, zones and the rest, as one change you can " +
			"preview and undo, from the data the migration copied; once it is applied, a job puts the data in place. Undoing it, or rolling the migration back, removes all of it.",
		Responses: api.ChangeSetResponses(a, "The change set that imports the accounts; a job puts their data in place once it is applied"),
	}
	api.Describe(&op, api.Info{Kind: KindMigration, Operation: "import", Permission: string(update), Risk: store.RiskMedium, DryRun: true, Reversible: true, Long: true})
	huma.Register(a, op, func(ctx context.Context, in *importInput) (*api.ChangeSetOutput, error) {
		if earlier, err := api.Replayed(ctx, svc.Pipeline, in.ChangeParams); earlier != nil || err != nil {
			return earlier, err
		}
		mig, err := Migration.Get(ctx, svc.Store, in.ID)
		if err != nil {
			return nil, err
		}
		if err := api.Authorize(ctx, svc.Authorizer, update, auth.Target{Scope: mig.Scope, Object: mig.ID}); err != nil {
			return nil, err
		}
		plan, err := m.buildImport(ctx, mig, in.Body.Accounts)
		if err != nil {
			return nil, err
		}
		// The import waits as pending before its changes go in, since the
		// hook that records an applied import may see them first.
		if !in.DryRun {
			if err := m.addPending(ctx, mig.ID, plan.record); err != nil {
				return nil, err
			}
		}
		out, err := api.Submit(ctx, svc.Pipeline, in.ChangeParams, plan.req)
		if err != nil || out == nil || out.Body == nil {
			if !in.DryRun {
				m.dropPending(ctx, mig.ID, plan.record)
			}
			return out, err
		}
		if in.DryRun {
			// A preview applied later, from the changes screen or by its
			// ID, becomes an import then.
			plan.record.ChangeSet = out.Body.ID
			if err := m.addPending(ctx, mig.ID, plan.record); err != nil {
				return nil, err
			}
			return out, nil
		}
		actor, _ := auth.ActorFrom(ctx)
		if err := m.promote(ctx, mig.ID, out.Body.ID, actor, madeBy(plan.record)); err != nil {
			return nil, err
		}
		return out, nil
	})
}

// ErrUnreachable is a source that couldn't be reached.
var ErrUnreachable = i18n.Define("migration.unreachable", http.StatusBadGateway,
	"{host} can't be reached over SSH: {reason}. Check its name or address, its port and that its firewall lets this server in.")
