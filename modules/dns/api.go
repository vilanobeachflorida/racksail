package dns

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

var tags = []string{"DNS"}

// Import sources.
const (
	SourceFile       = "file"
	SourceTransfer   = "transfer"
	SourceScan       = "scan"
	SourceConnection = "connection"
)

type zoneInput struct {
	ID store.ID `path:"id" doc:"The zone's ID"`
}

// LintRecordInput is a record to lint, as the editor has it.
type LintRecordInput struct {
	Key   string     `json:"key,omitempty" maxLength:"64" doc:"What identifies the record in the findings, such as its ID or its row; its place in the list when left out"`
	Name  string     `json:"name" maxLength:"253" doc:"The record's name relative to the zone" example:"www"`
	Type  RecordType `json:"type" enum:"A,AAAA,CNAME,ALIAS,MX,TXT,SRV,CAA,NS,PTR,TLSA,HTTPS,SVCB,DS" doc:"The record type"`
	TTL   uint32     `json:"ttl,omitempty" doc:"Its TTL in seconds; the zone's when left out"`
	Value string     `json:"value" maxLength:"8192" doc:"The record's value" example:"203.0.113.10"`
}

type lintInput struct {
	ID   store.ID `path:"id" doc:"The zone's ID"`
	Body struct {
		// Records replace the zone's own for the check, as the editor
		// shows them before they're saved.
		Records []LintRecordInput `json:"records,omitempty" maxItems:"20000" doc:"The records to check, as the editor shows them before they are saved; the zone's own records when left out"`
	}
}

type lintOutput struct {
	Body struct {
		Findings []Finding `json:"findings" doc:"What the linter found, errors first"`
	}
}

type propagationInput struct {
	ID   store.ID   `path:"id" doc:"The zone's ID"`
	Name string     `query:"name" maxLength:"253" doc:"The name to check, relative to the zone; the zone's own name when left out" example:"www"`
	Type RecordType `query:"type" required:"true" enum:"A,AAAA,CNAME,ALIAS,MX,TXT,SRV,CAA,NS,PTR,TLSA,HTTPS,SVCB,DS" doc:"The record type to check"`
}

type propagationOutput struct {
	Body PropagationReport
}

type recordPropagationInput struct {
	ID store.ID `path:"id" doc:"The record's ID"`
}

type delegationOutput struct {
	Body DelegationReport
}

// ImportSource says where an import's records come from.
type ImportSource struct {
	Source string `json:"source" enum:"file,transfer,scan,connection" doc:"Where the records come from: a zone file, a zone transfer from the domain's current server, a scan of its public records, or an outside DNS service through a connection"`
	// File is a zone file's text.
	File string `json:"file,omitempty" maxLength:"8388608" doc:"For a file, the zone file, in the format of RFC 1035"`
	// Server is the current primary to transfer from.
	Server string `json:"server,omitempty" maxLength:"253" doc:"For a transfer, the server to transfer the zone from: an address or a name" example:"ns1.old-host.example"`
	Port   int    `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"For a transfer, the server's port; 53 when left out"`
	// Key signs the transfer; it is used once and not kept.
	Key        *TSIGKey `json:"key,omitempty" doc:"For a transfer, the key it is signed with, when the server asks for one; it is used for this transfer only and not kept"`
	Connection store.ID `json:"connection,omitempty" doc:"For a connection, the connection to read the zone from"`
}

type previewInput struct {
	Body struct {
		ImportSource
		Scope store.Scope `json:"scope" doc:"Who the zone would belong to: an account, or the server"`
		Name  string      `json:"name" minLength:"3" maxLength:"253" doc:"The zone's name" example:"example.com"`
	}
}

// ImportPreview is what an import would bring in.
type ImportPreview struct {
	Zone     ImportedZone `json:"zone" doc:"The records read, and what was left out"`
	Findings []Finding    `json:"findings,omitempty" doc:"What the linter finds in the records read"`
	// Existing is the zone of that name this server has already.
	Existing store.ID `json:"existing,omitempty" doc:"The zone of that name this server has already, whose records the import would join"`
}

type previewOutput struct {
	Body ImportPreview
}

type importZoneInput struct {
	api.ChangeParams
	Body struct {
		Scope   store.Scope      `json:"scope" doc:"Who the zone belongs to: an account, or the server"`
		Name    string           `json:"name" minLength:"3" maxLength:"253" doc:"The zone's name" example:"example.com"`
		TTL     uint32           `json:"ttl,omitempty" maximum:"604800" doc:"The zone's TTL in seconds; the server's default when left out"`
		Source  string           `json:"source,omitempty" enum:"file,transfer,scan,connection" doc:"Where the records came from, for the timeline"`
		Records []ImportedRecord `json:"records" maxItems:"5000" doc:"The records to create, as a preview read them; a larger zone's other records are added afterwards"`
	}
}

type importRecordsInput struct {
	ID store.ID `path:"id" doc:"The zone's ID"`
	api.ChangeParams
	Body struct {
		Records []ImportedRecord `json:"records" maxItems:"5000" doc:"The records to add, at most 5000 at a time; those the zone has already are left as they are"`
		// Replace also removes records people added that the import
		// doesn't have; records other modules keep stay.
		Replace bool   `json:"replace,omitempty" doc:"Also remove the records people added that the import doesn't have; records other modules keep for their resources stay"`
		Source  string `json:"source,omitempty" enum:"file,transfer,scan,connection" doc:"Where the records came from, for the timeline"`
	}
}

type reverseInput struct {
	api.ChangeParams
	Body struct {
		Scope store.Scope `json:"scope" doc:"Who the zone belongs to: the server, or an account the block is routed to"`
		Block string      `json:"block" doc:"The address block: an IPv4 /8, /16 or /24, an IPv6 prefix of whole nibbles, or an IPv4 block smaller than a /24, whose provider delegates its reverse names as RFC 2317 describes" example:"203.0.113.0/24"`
		// Name is the provider's name for a classless block's zone.
		Name string `json:"name,omitempty" maxLength:"253" doc:"For an IPv4 block smaller than a /24, the zone's name as its provider delegates it, one label below the /24's reverse zone, such as 8-29.113.0.203.in-addr.arpa; the block's first octet and length, joined by a hyphen, when left out" example:"8-29.113.0.203.in-addr.arpa"`
		// Addresses add the PTR records of the server's addresses in the
		// block.
		Addresses bool `json:"addresses,omitempty" doc:"Add PTR records for the server's own addresses in the block, naming the server or the reverse name each address has"`
	}
}

type fileOutput struct {
	ContentType        string `header:"Content-Type" doc:"text/plain"`
	ContentDisposition string `header:"Content-Disposition" doc:"Names the file to save"`
	Body               []byte
}

// ZoneChange is a change set that changed a zone or its records.
type ZoneChange struct {
	ID      store.ID        `json:"id" doc:"The change set"`
	Title   string          `json:"title" doc:"What it did"`
	Actor   string          `json:"actor,omitempty" doc:"Who made it"`
	State   changeset.State `json:"state" enum:"planned,applying,applied,failed,undone" doc:"Where it is"`
	Changes int             `json:"changes" doc:"How many of the zone's records and settings it changed; none when it only ran one of the zone's actions"`
	UndoOf  store.ID        `json:"undoOf,omitempty" doc:"The change set it undid, when it is an undo"`
	// Undo are the permissions undoing it takes; none when there is
	// nothing to undo, as for an action that changed no settings.
	Undo      []string  `json:"undo,omitempty" doc:"The permissions undoing it takes, which put back everything it changed; left out when it changed no settings, as running an action such as a key rollover doesn't, so it can't be undone"`
	CreatedAt time.Time `json:"createdAt" doc:"When it was made"`
}

// changesSettings reports whether a change changed a resource's settings
// or labels, as creating and deleting one do and running an action
// doesn't.
func changesSettings(c changeset.ResourceChange) bool {
	switch c.Op {
	case changeset.OpCreate, changeset.OpDelete:
		return true
	}
	return !bytes.Equal(c.Before, c.After) || !maps.Equal(c.Labels, c.LabelsBefore)
}

// undoPermissions are the permissions undoing a change set takes, as the
// pipeline works the undo out: deleting what it created, putting back the
// settings and labels it changed, and creating again what it deleted. An
// action that changed no settings takes none, since nothing of it can be
// put back.
func undoPermissions(cs *changeset.ChangeSet) []string {
	created := map[store.ID]bool{}
	for _, c := range cs.Changes {
		if c.Op == changeset.OpCreate {
			created[c.ID] = true
		}
	}
	var out []string
	need := func(kind, op string) {
		if p := string(auth.KindPermission(kind, op)); !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	for _, c := range cs.Changes {
		switch {
		case c.Op == changeset.OpCreate:
			need(c.Kind, "delete")
		case c.Op == changeset.OpDelete:
			need(c.Kind, "create")
		case !created[c.ID] && changesSettings(c):
			need(c.Kind, "update")
		}
	}
	return out
}

type changesInput struct {
	ID     store.ID `path:"id" doc:"The zone's ID"`
	Cursor string   `query:"cursor" doc:"Continues the list where the page before it ended, as its next says"`
	Limit  int      `query:"limit" minimum:"0" maximum:"100" doc:"How many change sets to return at most; 25 when left out"`
}

type changesOutput struct {
	Body struct {
		Changes []ZoneChange `json:"changes" doc:"The change sets on this page, newest first"`
		Next    string       `json:"next,omitempty" doc:"The cursor of the next page; empty on the last one. A page can be short, or empty, and still have one after it"`
	}
}

// changesLimit is how many change sets a page of a zone's history has
// unless it asks for another number.
const changesLimit = 25

// changesScan is how many of the panel's change sets one page of a zone's
// history looks through at most, whatever it finds of the zone among them,
// so a page of a quiet zone's history is quick to answer however many
// change sets the panel keeps; the next page carries on from there.
const changesScan = 500

// RegisterAPI implements modules.APIProvider.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	register := func(op huma.Operation, info api.Info) *huma.Operation {
		op.Tags, op.Security = tags, api.Protected
		api.Describe(&op, info)
		return &op
	}
	zoneOf := func(ctx context.Context, id store.ID) (*store.Object[ZoneSpec, ZoneStatus], error) {
		z, err := Zone.Get(ctx, svc.Store, id)
		if err != nil {
			return nil, err
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, z.Meta); err != nil {
			return nil, err
		}
		return z, nil
	}
	read := func(op string) api.Info {
		return api.Info{Kind: Zone.Name(), Operation: op, Permission: string(api.ReadPermission(Zone.Name())), Risk: store.RiskRead}
	}

	huma.Register(a, *register(huma.Operation{
		OperationID: "lintDnsZone", Method: http.MethodPost, Path: api.Prefix + "/dns/zones/{id}/lint",
		Summary: "Lint a zone's records",
		Description: "Checks a zone's records together, or the records the editor shows before they are saved: CNAMEs at the zone's own name or " +
			"beside other records, duplicates, records that point at names the zone doesn't have, more than one SPF record and the like. " +
			"Errors are what validation refuses; warnings are worth a look.",
	}, read("lint")), func(ctx context.Context, in *lintInput) (*lintOutput, error) {
		z, err := zoneOf(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		findings, err := m.lintZone(ctx, svc.Store, z, in.Body.Records)
		if err != nil {
			return nil, err
		}
		out := &lintOutput{}
		out.Body.Findings = findings
		return out, nil
	})

	huma.Register(a, *register(huma.Operation{
		OperationID: "checkDnsPropagation", Method: http.MethodGet, Path: api.Prefix + "/dns/zones/{id}/propagation",
		Summary: "Check a name's propagation",
		Description: "Asks the zone's name servers and well-known public resolvers (Cloudflare, Google, Quad9 and OpenDNS) what they answer " +
			"for a name and type, and compares that with what the zone has. It queries servers outside this one, so it only runs when you ask.",
	}, read("propagation")), func(ctx context.Context, in *propagationInput) (*propagationOutput, error) {
		z, err := zoneOf(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		rel := cleanName(in.Name)
		if rel == "" {
			rel = Apex
		}
		if !validRelativeName(rel) {
			return nil, i18n.Invalid(i18n.Field("name", i18n.ErrBadValue, "reason", "use a name relative to the zone, such as @ or www"))
		}
		expected, err := expectedValues(ctx, svc.Store, z, rel, in.Type)
		if err != nil {
			return nil, err
		}
		ctx, err = m.withRequestReach(ctx, svc)
		if err != nil {
			return nil, err
		}
		return &propagationOutput{Body: *m.propagation(ctx, z, absoluteName(rel, z.Spec.Name), in.Type, expected, true)}, nil
	})

	// A record's propagation asks the world only about a name and type the
	// zone has, so the call can't make up a name whose own servers would
	// get what it carries, as checkDnsPropagation's name could, and only
	// the public resolvers, so it doesn't tell name servers the zone's
	// owner named which record it was called for.
	huma.Register(a, *register(huma.Operation{
		OperationID: "checkDnsRecordPropagation", Method: http.MethodGet, Path: api.Prefix + "/dns/records/{id}/propagation",
		Summary: "Check a record's propagation",
		Description: "Asks well-known public resolvers (Cloudflare, Google, Quad9 and OpenDNS) what they answer for the record's name and type, " +
			"and compares that with what the zone has for them. The zone's own name servers, which whoever edits the zone names, are left to " +
			"checkDnsPropagation. It queries servers outside this one, so it only runs when you ask.",
	}, api.Info{Kind: Record.Name(), Operation: "propagation", Permission: string(api.ReadPermission(Record.Name())), Risk: store.RiskRead}),
		func(ctx context.Context, in *recordPropagationInput) (*propagationOutput, error) {
			rec, err := Record.Get(ctx, svc.Store, in.ID)
			if err != nil {
				return nil, err
			}
			if err := api.AuthorizeRead(ctx, svc.Authorizer, rec.Meta); err != nil {
				return nil, err
			}
			z, err := Zone.Get(ctx, svc.Store, rec.Spec.Zone)
			if err != nil {
				return nil, err
			}
			expected, err := expectedValues(ctx, svc.Store, z, rec.Spec.Name, rec.Spec.Type)
			if err != nil {
				return nil, err
			}
			ctx, err = m.withRequestReach(ctx, svc)
			if err != nil {
				return nil, err
			}
			return &propagationOutput{Body: *m.propagation(ctx, z, absoluteName(rec.Spec.Name, z.Spec.Name), rec.Spec.Type, expected, false)}, nil
		})

	huma.Register(a, *register(huma.Operation{
		OperationID: "checkDnsDelegation", Method: http.MethodGet, Path: api.Prefix + "/dns/zones/{id}/delegation",
		Summary: "Check a zone's delegation",
		Description: "Asks the parent zone's name servers which name servers they delegate the zone to, which host records they have for " +
			"name servers inside it and which DS records, and compares them with the zone's; then asks each name server whether it answers " +
			"for the zone. It queries servers outside this one, so it only runs when you ask.",
	}, read("delegation")), func(ctx context.Context, in *zoneInput) (*delegationOutput, error) {
		z, err := zoneOf(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		ctx, err = m.withRequestReach(ctx, svc)
		if err != nil {
			return nil, err
		}
		return &delegationOutput{Body: *m.delegation(ctx, z)}, nil
	})

	huma.Register(a, *register(huma.Operation{
		OperationID: "previewDnsImport", Method: http.MethodPost, Path: api.Prefix + "/dns/import/preview",
		Summary: "Read records to import",
		Description: "Reads a zone's records from a zone file, a zone transfer from its current server, a scan of its public records or an " +
			"outside DNS service, and lints them, without changing anything. Transfers and scans query servers outside this one.",
	}, api.Info{Kind: Zone.Name(), Operation: "import_preview", Permission: string(auth.KindPermission(Zone.Name(), "create")), Risk: store.RiskRead}),
		func(ctx context.Context, in *previewInput) (*previewOutput, error) {
			b := in.Body
			if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(Zone.Name(), "create"), auth.Target{Scope: b.Scope}); err != nil {
				return nil, err
			}
			name := cleanName(b.Name)
			if !validZoneName(name) {
				return nil, i18n.Invalid(i18n.Field("body.name", i18n.ErrBadValue, "reason", "use a domain name, such as example.com"))
			}
			if fe, ok := suffixField(ctx, "body.name", name); !ok {
				return nil, i18n.Invalid(fe)
			}
			zone, err := m.readImport(ctx, svc, b.Scope, name, b.ImportSource)
			if err != nil {
				return nil, err
			}
			out := &previewOutput{}
			out.Body.Zone = *zone
			list := make([]LintRecord, len(zone.Records))
			for i, r := range zone.Records {
				list[i] = LintRecord{Key: fmt.Sprint(i), Name: r.Name, Type: r.Type, TTL: r.TTL, Value: r.Value}
			}
			out.Body.Findings = sortFindings(Lint(LintZone{Name: name, TTL: zone.TTL}, list))
			if existing, err := zoneByName(ctx, svc.Store, name); err == nil && existing != nil && api.AuthorizeRead(ctx, svc.Authorizer, existing.Meta) == nil {
				out.Body.Existing = existing.ID
			}
			return out, nil
		})

	op := register(huma.Operation{
		OperationID: "importDnsZone", Method: http.MethodPost, Path: api.Prefix + "/dns/zones/import",
		Summary: "Import a zone",
		Description: "Creates a zone with the records an import read, as one change you can preview and undo. The zone gets no default records; " +
			"its name servers and SOA record are this server's.",
		Responses: api.ChangeSetResponses(a, "The change set, applied to the settings; its job publishes the zone"),
	}, api.Info{Kind: Zone.Name(), Operation: "import", Permission: string(auth.KindPermission(Zone.Name(), "create")), Risk: store.RiskLow, DryRun: true, Reversible: true})
	// The import's change set says it's one in its title, so once it is
	// applied, however that happens, the module announces it; see
	// announceImport.
	huma.Register(a, *op, func(ctx context.Context, in *importZoneInput) (*api.ChangeSetOutput, error) {
		b := in.Body
		name := cleanName(b.Name)
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			if len(b.Records) == 0 {
				return changeset.Request{}, ErrNothingToImport.New()
			}
			zoneID := store.NewID(Zone.Info().Prefix)
			spec, err := json.Marshal(ZoneSpec{Name: name, Mode: ModePrimary, TTL: b.TTL, Empty: true})
			if err != nil {
				return changeset.Request{}, err
			}
			changes := []changeset.Change{{Op: changeset.OpCreate, Kind: Zone.Name(), ID: zoneID, Scope: b.Scope, Spec: spec}}
			recs, err := recordChanges(zoneID, b.Scope, b.Records)
			if err != nil {
				return changeset.Request{}, err
			}
			return changeset.Request{Title: importTitle(name, b.Source, false), Changes: append(changes, recs...)}, nil
		})
	})

	op = register(huma.Operation{
		OperationID: "importDnsRecords", Method: http.MethodPost, Path: api.Prefix + "/dns/zones/{id}/records/import",
		Summary: "Import records into a zone",
		Description: "Adds the records an import read to a zone, leaving those it has already, as one change you can preview and undo; " +
			"with replace, the records people added that the import doesn't have go too.",
		Responses: api.ChangeSetResponses(a, "The change set, applied to the settings; its job publishes the zone"),
	}, api.Info{Kind: Record.Name(), Operation: "import", Permission: string(auth.KindPermission(Record.Name(), "create")), Risk: store.RiskMedium, DryRun: true, Reversible: true})
	huma.Register(a, *op, func(ctx context.Context, in *importRecordsInput) (*api.ChangeSetOutput, error) {
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			z, err := zoneOf(ctx, in.ID)
			if err != nil {
				return changeset.Request{}, err
			}
			if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(Record.Name(), "create"), auth.Target{Scope: z.Scope}); err != nil {
				return changeset.Request{}, err
			}
			changes, err := mergeChanges(ctx, svc.Store, z, in.Body.Records, in.Body.Replace)
			if err != nil {
				return changeset.Request{}, err
			}
			if len(changes) == 0 {
				return changeset.Request{}, ErrNothingToImport.New()
			}
			return changeset.Request{Title: importTitle(z.Spec.Name, in.Body.Source, true), Changes: changes}, nil
		})
	})

	op = register(huma.Operation{
		OperationID: "createDnsReverseZone", Method: http.MethodPost, Path: api.Prefix + "/dns/zones/reverse",
		Summary: "Create a reverse zone",
		Description: "Creates the reverse zone of an address block the server owns, such as 113.0.203.in-addr.arpa for 203.0.113.0/24, " +
			"optionally with PTR records for the server's own addresses in it. The block's provider then delegates the zone to this server. " +
			"An IPv4 block smaller than a /24 gets a zone of its own, which its provider points the block's reverse names at, as RFC 2317 describes.",
		Responses: api.ChangeSetResponses(a, "The change set, applied to the settings; its job publishes the zone"),
	}, api.Info{Kind: Zone.Name(), Operation: "reverse", Permission: string(auth.KindPermission(Zone.Name(), "create")), Risk: store.RiskLow, DryRun: true, Reversible: true})
	huma.Register(a, *op, func(ctx context.Context, in *reverseInput) (*api.ChangeSetOutput, error) {
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(Zone.Name(), "create"), auth.Target{Scope: in.Body.Scope}); err != nil {
				return changeset.Request{}, err
			}
			return m.reverseRequest(ctx, svc, in.Body.Scope, in.Body.Block, cleanName(in.Body.Name), in.Body.Addresses)
		})
	})

	huma.Register(a, *register(huma.Operation{
		OperationID: "exportDnsZone", Method: http.MethodGet, Path: api.Prefix + "/dns/zones/{id}/file",
		Summary: "Download a zone's file",
		Description: "Writes the zone as a zone file in the format of RFC 1035, with its SOA and NS records and every record, as Knot DNS " +
			"loads it before signing. Another server can import it.",
		Responses: map[string]*huma.Response{"200": {Description: "The zone file", Content: map[string]*huma.MediaType{"text/plain": {}}}},
	}, read("export")), func(ctx context.Context, in *zoneInput) (*fileOutput, error) {
		z, err := zoneOf(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		env, err := m.environment(ctx, svc.Store, m.facts(ctx, svc))
		if err != nil {
			return nil, err
		}
		b, err := m.buildZone(ctx, svc.Store, z, env)
		if err != nil {
			return nil, err
		}
		return &fileOutput{
			ContentType: "text/plain; charset=utf-8", ContentDisposition: `attachment; filename="` + z.Spec.Name + `.zone"`,
			Body: b.file.Render(),
		}, nil
	})

	huma.Register(a, *register(huma.Operation{
		OperationID: "listDnsZoneChanges", Method: http.MethodGet, Path: api.Prefix + "/dns/zones/{id}/changes",
		Summary: "List a zone's changes",
		Description: "Lists the change sets that changed a zone's settings or records, newest first, from those the panel keeps; each can be " +
			"opened and undone from the change sets' own operations. Each page looks through a share of the panel's change sets, so a page " +
			"can be short, or empty, and still have one after it: carry on with next until it is empty.",
	}, read("changes")), func(ctx context.Context, in *changesInput) (*changesOutput, error) {
		z, err := zoneOf(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		list, next, err := m.zoneChanges(ctx, svc, z, in.Cursor, in.Limit)
		if err != nil {
			return nil, err
		}
		out := &changesOutput{}
		out.Body.Changes, out.Body.Next = list, next
		return out, nil
	})
}

// facts asks the server about itself, for what plans would know.
func (m *Module) facts(ctx context.Context, svc *modules.Services) system.MachineFacts {
	if svc == nil || svc.Agent == nil {
		return system.MachineFacts{}
	}
	facts, _ := agentFacts(ctx, svc)
	return facts
}

// lintZone lints a zone's records, or the records the editor proposes.
func (m *Module) lintZone(ctx context.Context, rd store.Reader, z *store.Object[ZoneSpec, ZoneStatus], proposed []LintRecordInput) ([]Finding, error) {
	var list []LintRecord
	if proposed == nil {
		recs, err := zoneRecords(ctx, rd, z.ID)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			list = append(list, lintRecord(string(r.ID), r.Spec))
		}
	} else {
		for i, r := range proposed {
			key := r.Key
			if key == "" {
				key = fmt.Sprint(i)
			}
			list = append(list, LintRecord{Key: key, Name: cleanName(r.Name), Type: r.Type, TTL: r.TTL, Value: r.Value})
		}
	}
	lz := LintZone{Name: z.Spec.Name, TTL: z.Status.TTL, Nameservers: z.Status.Nameservers}
	if lz.TTL == 0 {
		lz.TTL = z.Spec.TTL
	}
	for _, g := range z.Status.Glue {
		lz.Managed = append(lz.Managed, g.Name)
	}
	return sortFindings(Lint(lz, list)), nil
}

// sortFindings puts errors first.
func sortFindings(f []Finding) []Finding {
	if f == nil {
		return []Finding{}
	}
	sort.SliceStable(f, func(i, j int) bool { return f[i].Severity == SeverityError && f[j].Severity != SeverityError })
	return f
}

// expectedValues are what a zone has for a name and type.
func expectedValues(ctx context.Context, rd store.Reader, z *store.Object[ZoneSpec, ZoneStatus], rel string, t RecordType) ([]string, error) {
	recs, err := zoneRecords(ctx, rd, z.ID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range recs {
		if r.Spec.Name != rel {
			continue
		}
		switch {
		case r.Spec.Type == t:
			v, err := NormalizeValue(r.Spec.Type, r.Spec.Value)
			switch {
			case err != nil:
			case t == TypeALIAS:
				// An ALIAS is asked for as an A record, which its IPv4
				// addresses answer.
				out = append(out, aliasAddresses(r, true)...)
			default:
				out = append(out, v)
			}
		case r.Spec.Type == TypeALIAS && (t == TypeA || t == TypeAAAA):
			out = append(out, aliasAddresses(r, t == TypeA)...)
		}
	}
	if rel == Apex && t == TypeNS {
		out = append(out, z.Status.Nameservers...)
	}
	sort.Strings(out)
	return slices.Compact(out), nil
}

// aliasAddresses are the IPv4 or the IPv6 addresses an ALIAS record was
// flattened to.
func aliasAddresses(r *store.Object[RecordSpec, RecordStatus], v4 bool) []string {
	var out []string
	for _, a := range r.Status.Addresses {
		if addr, err := netip.ParseAddr(a); err == nil && addr.Is4() == v4 {
			out = append(out, a)
		}
	}
	return out
}

// reachOf is where the queries of the request in ctx may go: the
// server's administrators reach the networks behind it, and account
// owners the internet and the server's own addresses.
func reachOf(ctx context.Context, svc *modules.Services, env environment) reach {
	var rc reach
	for _, a := range env.addresses {
		for _, ip := range []netip.Addr{a.IP, a.Public} {
			if ip.IsValid() {
				rc.own = append(rc.own, ip.Unmap().WithZone(""))
			}
		}
	}
	rc.private = api.Authorize(ctx, svc.Authorizer, auth.KindPermission(Zone.Name(), "create"), auth.Target{Scope: store.ServerScope()}) == nil
	return rc
}

// withRequestReach limits the queries of the request in ctx to where it
// may reach.
func (m *Module) withRequestReach(ctx context.Context, svc *modules.Services) (context.Context, error) {
	env, err := m.environment(ctx, svc.Store, system.MachineFacts{})
	if err != nil {
		return ctx, err
	}
	return withReach(ctx, reachOf(ctx, svc, env)), nil
}

// readImport reads what an import would bring in.
func (m *Module) readImport(ctx context.Context, svc *modules.Services, scope store.Scope, name string, src ImportSource) (*ImportedZone, error) {
	switch src.Source {
	case SourceFile:
		z, err := ParseZoneFile(name, []byte(src.File))
		if err != nil {
			return nil, ErrBadZoneFile.New("reason", err.Error())
		}
		return z, nil
	case SourceTransfer:
		port := src.Port
		if port == 0 {
			port = 53
		}
		env, err := m.environment(ctx, svc.Store, system.MachineFacts{})
		if err != nil {
			return nil, err
		}
		rc := reachOf(ctx, svc, env)
		return m.transfer(ctx, name, src.Server, port, src.Key, rc.own, rc.private)
	case SourceScan:
		ctx, err := m.withRequestReach(ctx, svc)
		if err != nil {
			return nil, err
		}
		return m.scan(ctx, name)
	case SourceConnection:
		c, err := Connection.Get(ctx, svc.Store, src.Connection)
		if err != nil {
			return nil, ErrConnectionMissing.New("connection", string(src.Connection))
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, c.Meta); err != nil {
			return nil, err
		}
		if c.Scope != scope && c.Scope.Level != store.ScopeServer {
			return nil, ErrConnectionMissing.New("connection", string(src.Connection))
		}
		return m.providerRecords(ctx, svc.Store, c.ID, name)
	}
	return nil, i18n.Invalid(i18n.Field("body.source", i18n.ErrBadValue, "reason", "use file, transfer, scan or connection"))
}

// recordChanges are the creates of imported records in a zone.
func recordChanges(zone store.ID, scope store.Scope, records []ImportedRecord) ([]changeset.Change, error) {
	out := make([]changeset.Change, 0, len(records))
	seen := map[ImportedRecord]bool{}
	for i, r := range records {
		value, err := NormalizeValue(r.Type, r.Value)
		name := cleanName(r.Name)
		if name == "" {
			name = Apex
		}
		if err != nil || !validRelativeName(name) {
			reason := "the name isn't one in the zone"
			if err != nil {
				reason = err.Error()
			}
			return nil, i18n.Invalid(i18n.Field(fmt.Sprintf("body.records[%d]", i), i18n.ErrBadValue, "reason", reason))
		}
		key := ImportedRecord{Name: name, Type: r.Type, TTL: r.TTL, Value: value}
		if seen[key] {
			continue
		}
		seen[key] = true
		raw, err := json.Marshal(RecordSpec{Zone: zone, Name: name, Type: r.Type, TTL: r.TTL, Value: value})
		if err != nil {
			return nil, err
		}
		out = append(out, changeset.Change{Op: changeset.OpCreate, Kind: Record.Name(), Scope: scope, Spec: raw})
	}
	return out, nil
}

// mergeChanges adds imported records to a zone's: those it has already
// stay, and with replace the records people added that the import doesn't
// have go, deletes first.
func mergeChanges(ctx context.Context, rd store.Reader, z *store.Object[ZoneSpec, ZoneStatus], records []ImportedRecord, replace bool) ([]changeset.Change, error) {
	existing, err := zoneRecords(ctx, rd, z.ID)
	if err != nil {
		return nil, err
	}
	key := func(name string, t RecordType, value string) string {
		v, err := NormalizeValue(t, value)
		if err != nil {
			v = value
		}
		return name + "\x00" + string(t) + "\x00" + v
	}
	have := map[string]bool{}
	for _, r := range existing {
		have[key(r.Spec.Name, r.Spec.Type, r.Spec.Value)] = true
	}
	var fresh []ImportedRecord
	incoming := map[string]bool{}
	for _, r := range records {
		name := cleanName(r.Name)
		if name == "" {
			name = Apex
		}
		k := key(name, r.Type, r.Value)
		incoming[k] = true
		if !have[k] {
			fresh = append(fresh, r)
		}
	}
	var changes []changeset.Change
	if replace {
		for _, r := range existing {
			if _, kept := r.Labels[capabilities.OwnerLabel]; kept || incoming[key(r.Spec.Name, r.Spec.Type, r.Spec.Value)] {
				continue
			}
			changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: Record.Name(), ID: r.ID})
		}
	}
	creates, err := recordChanges(z.ID, z.Scope, fresh)
	if err != nil {
		return nil, err
	}
	return append(changes, creates...), nil
}

// reverseRequest builds the creation of a reverse zone, with PTR records
// for the server's addresses in its block. An IPv4 block smaller than a
// /24 gets a classless zone, under the name its provider chose.
func (m *Module) reverseRequest(ctx context.Context, svc *modules.Services, scope store.Scope, block, given string, addresses bool) (changeset.Request, error) {
	prefix, err := netip.ParsePrefix(block)
	if err != nil {
		return changeset.Request{}, ErrBadBlock.New("block", block, "reason", "it isn't an address block such as 203.0.113.0/24")
	}
	zone := ZoneSpec{Mode: ModePrimary, Empty: true}
	ptrName := ReverseName
	if prefix.Addr().Is4() && prefix.Bits() > 24 {
		classless, err := ParseClassless(block)
		if err != nil {
			return changeset.Request{}, ErrBadBlock.New("block", block, "reason", err.Error())
		}
		zone.Name, zone.Block = given, classless.String()
		if zone.Name == "" {
			zone.Name = ClasslessZone(classless)
		}
		if err := checkClassless(zone.Name, classless); err != nil {
			return changeset.Request{}, ErrBadBlock.New("block", block, "reason", err.Error())
		}
		ptrName = func(a netip.Addr) string { return classlessName(a, zone.Name) }
	} else if zone.Name, err = ReverseZone(prefix); err != nil {
		return changeset.Request{}, ErrBadBlock.New("block", block, "reason", err.Error())
	}
	name := zone.Name
	zoneID := store.NewID(Zone.Info().Prefix)
	spec, _ := json.Marshal(zone)
	changes := []changeset.Change{{Op: changeset.OpCreate, Kind: Zone.Name(), ID: zoneID, Scope: scope, Spec: spec}}
	if addresses {
		env, err := m.environment(ctx, svc.Store, m.facts(ctx, svc))
		if err != nil {
			return changeset.Request{}, err
		}
		seen := map[string]bool{}
		for _, a := range env.addresses {
			ip := a.Reached()
			if !prefix.Contains(ip) || seen[ip.String()] {
				continue
			}
			seen[ip.String()] = true
			target := cleanName(a.ReverseName)
			if target == "" {
				target = env.hostname
			}
			if !validHostname(target) {
				continue
			}
			rel, ok := relativeName(ptrName(ip), name)
			if !ok {
				continue
			}
			raw, _ := json.Marshal(RecordSpec{Zone: zoneID, Name: rel, Type: TypePTR, Value: target})
			changes = append(changes, changeset.Change{Op: changeset.OpCreate, Kind: Record.Name(), Scope: scope, Spec: raw})
		}
	}
	return changeset.Request{Title: "Create the reverse zone " + name, Changes: changes}, nil
}

// zoneChanges finds a page of the kept change sets that changed a zone or
// its records and that the caller may see in full, newest first, from
// where cursor says the page before ended. It looks through changesScan of
// the panel's change sets at most, and returns the cursor of the page
// after it unless it reached the oldest.
func (m *Module) zoneChanges(ctx context.Context, svc *modules.Services, z *store.Object[ZoneSpec, ZoneStatus], cursor string, limit int) ([]ZoneChange, string, error) {
	actor, err := api.Actor(ctx)
	if err != nil {
		return nil, "", err
	}
	if limit <= 0 || limit > 100 {
		limit = changesLimit
	}
	about := func(c changeset.ResourceChange) bool {
		if c.ID == z.ID {
			return true
		}
		if c.Kind != Record.Name() {
			return false
		}
		for _, raw := range []json.RawMessage{c.After, c.Before} {
			var spec RecordSpec
			if len(raw) > 0 && json.Unmarshal(raw, &spec) == nil && spec.Zone == z.ID {
				return true
			}
		}
		return false
	}
	// Whole scopes the caller may read a kind in, so the changes of a
	// large import aren't each asked about.
	readable := map[string]bool{}
	visible := func(cs *changeset.ChangeSet) bool {
		for _, c := range cs.Changes {
			perm := api.ReadPermission(c.Kind)
			key := string(perm) + "\x00" + c.Scope.String()
			if ok, known := readable[key]; !known {
				ok = svc.Authorizer.Authorize(ctx, actor, perm, auth.Target{Scope: c.Scope}) == nil
				readable[key] = ok
				if ok {
					continue
				}
			} else if ok {
				continue
			}
			if svc.Authorizer.Authorize(ctx, actor, perm, auth.Target{Scope: c.Scope, Object: c.ID}) != nil {
				return false
			}
		}
		return true
	}
	scan := changesScan
	if m.historyScan > 0 {
		scan = m.historyScan
	}
	out := []ZoneChange{}
	q := changeset.ListQuery{Cursor: cursor, Limit: 100}
	scanned := 0
	for {
		list, next, err := svc.Pipeline.List(ctx, q)
		if err != nil {
			return nil, "", err
		}
		for i, cs := range list {
			scanned++
			// A change set that ran one of the zone's actions is the
			// zone's, though it changed none of its settings.
			ours, n := false, 0
			for _, c := range cs.Changes {
				if about(c) {
					ours = true
					if changesSettings(c) {
						n++
					}
				}
			}
			if ours && visible(cs) {
				zc := ZoneChange{ID: cs.ID, Title: cs.Title, State: cs.State, Changes: n, UndoOf: cs.UndoOf, Undo: undoPermissions(cs), CreatedAt: cs.CreatedAt}
				if cs.Actor != nil {
					zc.Actor = cs.Actor.Name
				}
				out = append(out, zc)
			}
			if len(out) == limit || scanned == scan {
				if i == len(list)-1 && next == "" {
					return out, "", nil
				}
				return out, store.EncodeCursor(cs.ID), nil
			}
		}
		if next == "" {
			return out, "", nil
		}
		q.Cursor = next
	}
}
