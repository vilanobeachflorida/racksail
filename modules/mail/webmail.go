package mail

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// Webmail is Roundcube from Debian's packages, run by its own PHP as a site
// the mail module keeps: served through the edge at its host and at
// webmail.<domain>, asleep while nobody uses it.

type webmailReconciler struct{ m *Module }

// webmailHost is where webmail is served besides the domains' own names.
func webmailHost(w WebmailSpec, hostname string) string {
	if w.Host != "" {
		return w.Host
	}
	return "webmail." + hostname
}

// themeColors are the panel theme's colors webmail takes: the server's
// theme where an admin set one, the default theme otherwise.
func (m *Module) themeColors(ctx context.Context, rd store.Reader) *render.Colors {
	tokens := theme.Default().Tokens.Light
	if list, err := rd.List(ctx, store.Query{Kind: "core.theme", Limit: 50}); err == nil {
		for _, r := range list.Items {
			if r.Scope.Level != store.ScopeServer || r.Deleted() {
				continue
			}
			var spec struct {
				Theme json.RawMessage `json:"theme"`
			}
			if json.Unmarshal(r.Spec, &spec) != nil {
				continue
			}
			if t, err := theme.Parse(spec.Theme); err == nil {
				tokens = t.Tokens.Light
			}
		}
	}
	// The accent is what the panel colors primary actions, links and
	// selections with.
	return &render.Colors{Brand: string(tokens.Accent), OnBrand: string(tokens.AccentText), Link: string(tokens.Accent)}
}

func (r *webmailReconciler) Plan(ctx context.Context, obj *store.Object[WebmailSpec, WebmailStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{Steps: []agent.Step{
			EnsureUnits.Titled("Remove webmail's units", EnsureUnitsInput{Set: UnitsWebmail, Remove: true}),
			agent.RemovePath.Titled("Remove Racksail's webmail plugin", agent.RemovePathInput{Path: path.Dir(render.RoundcubePlugin), Recursive: true}),
			agent.RemovePath.Titled("Remove webmail's settings", agent.RemovePathInput{Path: render.RoundcubeConfig}),
			agent.RemovePath.Titled("Remove webmail's PHP settings", agent.RemovePathInput{Path: webmailConf, Recursive: true}),
			agent.RemovePath.Titled("Remove webmail's data", agent.RemovePathInput{Path: render.WebmailState, Recursive: true}),
			agent.DeleteUser.Titled("Remove webmail's user", agent.DeleteUserInput{Name: render.WebmailUser}),
		}}, nil
	}
	p, err := r.m.newPlan(ctx, req)
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps, err := p.install("roundcube")
	if err != nil {
		return reconcile.Plan{}, err
	}
	des, err := p.secret(secretDESKey)
	if err != nil {
		return reconcile.Plan{}, err
	}
	w := render.Webmail{
		ProductName: obj.Spec.ProductName, Plugins: render.SortedPlugins(orDefaultList(obj.Spec.Plugins, defaultWebmailPlugins)),
		UploadMB: orDefaultInt(obj.Spec.UploadMB, defaultUploadMB), SessionHrs: orDefaultInt(obj.Spec.SessionHours, defaultSessionHours),
		DESKey: des,
	}
	if obj.Spec.Theme != "roundcube" {
		w.Colors = r.m.themeColors(ctx, req.Read)
	}
	steps = append(steps,
		agent.EnsureUser.Titled("Add webmail's user", agent.EnsureUserInput{Name: render.WebmailUser, System: true, Home: "/nonexistent", Locked: true, Comment: "Racksail webmail"}),
		dir(render.WebmailState, 0o750, system.Owner{User: render.WebmailUser, Group: render.WebmailUser}),
		dir(render.WebmailState+"/temp", 0o750, system.Owner{User: render.WebmailUser, Group: render.WebmailUser}),
		dir(webmailConf, 0o750, ownerWebmail),
		dir(path.Dir(render.RoundcubeConfig), 0o755, system.Owner{}),
		dir(path.Dir(render.RoundcubePlugin), 0o755, system.Owner{}),
		writeConfig("Configure webmail", []ConfigFile{
			file(render.RoundcubeConfig, render.RoundcubeConfigFile(w), 0o640, ownerWebmail),
			file(render.RoundcubePlugin, render.RoundcubePluginFile(), 0o644, system.Owner{}),
			file(render.WebmailPHPIni, render.WebmailPHPIniFile(w), 0o640, ownerWebmail),
		}, nil, []string{render.WebmailBase + ".service"}),
		InitWebmailDB.Titled("Set up webmail's database", agent.Empty{}),
		EnsureUnits.Titled("Install webmail's units", EnsureUnitsInput{Set: UnitsWebmail}),
		agent.EnableUnits.Titled("Answer webmail at boot", agent.UnitsInput{Names: []string{render.WebmailBase + ".socket"}}),
		agent.StartUnit.Titled("Answer webmail", agent.UnitInput{Name: render.WebmailBase + ".socket"}),
	)
	return reconcile.Plan{Steps: steps, Effects: p.effects, Checks: []reconcile.HealthCheck{
		{Name: "webmail's socket", Type: "unit", Target: render.WebmailBase + ".socket"},
	}}, nil
}

func orDefaultList(list, d []string) []string {
	if len(list) == 0 {
		return slices.Clone(d)
	}
	return list
}

func (r *webmailReconciler) Apply(ctx context.Context, obj *store.Object[WebmailSpec, WebmailStatus], plan reconcile.Plan, ex reconcile.Executor) (WebmailStatus, error) {
	st := obj.Status
	if _, err := run(ctx, obj.Generation, plan, ex, &st.Status); err != nil {
		return st, err
	}
	svc := r.m.services()
	if svc == nil {
		return st, nil
	}
	if obj.Deleted() {
		r.m.deleteRoutes(ctx, obj.ID)
	} else {
		host := webmailHost(obj.Spec, r.m.hostname(ctx, svc.Store))
		if rt := r.m.router(); rt != nil {
			routesMu.Lock()
			err := rt.SetRoutes(ctx, obj.ID, []edge.Route{webmailRoute("webmail", obj.ID, []string{host})})
			routesMu.Unlock()
			if err != nil {
				return st, err
			}
		}
		st.URLs = []string{"https://" + host + "/"}
	}
	// Every domain's webmail.<domain> follows webmail being there or not.
	domains, _, err := Domain.List(ctx, svc.Store, store.Query{Limit: store.MaxLimit})
	if err != nil {
		return st, err
	}
	for _, d := range domains {
		if d.Deleted() {
			continue
		}
		if !obj.Deleted() && d.Spec.Webmail != "off" {
			st.URLs = append(st.URLs, "https://webmail."+d.Spec.Name+"/")
		}
		if err := r.m.setDomainRoutes(ctx, d); err != nil {
			return st, err
		}
	}
	return st, nil
}

// WebmailSession is how the panel opens a mailbox in webmail: a form
// posted to webmail with a sign-in token.
type WebmailSession struct {
	URL     string    `json:"url" doc:"Where to post the token, webmail's sign-in"`
	Field   string    `json:"field" doc:"The form field the token goes in"`
	Token   string    `json:"token" doc:"The sign-in token, which webmail passes to the mail server as the mailbox's password"`
	Expires time.Time `json:"expires" doc:"When the token stops working"`
}

// openWebmail makes a sign-in token for a mailbox, valid for webmail's
// session length.
func (m *Module) openWebmail(ctx context.Context, rd store.Reader, mb *store.Object[MailboxSpec, MailboxStatus]) (*WebmailSession, error) {
	w, err := webmailOf(ctx, rd)
	if err != nil {
		return nil, err
	}
	if w == nil || w.Status.Phase != store.PhaseReady {
		return nil, ErrNoWebmail.New()
	}
	key, err := m.secret(ctx, nil, secretToken)
	if err != nil {
		return nil, err
	}
	hours := orDefaultInt(w.Spec.SessionHours, defaultSessionHours)
	expires := time.Now().Add(time.Duration(hours) * time.Hour)
	token, err := mailauth.MintToken(key, mb.Spec.Address, expires)
	if err != nil {
		return nil, err
	}
	host := webmailHost(w.Spec, m.hostname(ctx, rd))
	_, domain, _ := mailauth.SplitAddress(mb.Spec.Address)
	if d, err := domainOf(ctx, rd, mb.Scope, mb.Spec.Address); err == nil && d != nil && d.Spec.Webmail != "off" {
		host = "webmail." + domain
	}
	return &WebmailSession{URL: "https://" + host + "/?_task=login", Field: render.SSOField, Token: token, Expires: expires.UTC()}, nil
}

// auditWebmail records that someone opened a mailbox in webmail, which
// lets them read its mail as its owner does, or that they tried to.
func (m *Module) auditWebmail(ctx context.Context, mb *store.Object[MailboxSpec, MailboxStatus], cause error) {
	svc := m.services()
	actor, signedIn := auth.ActorFrom(ctx)
	if svc == nil || svc.Audit == nil || !signedIn {
		return
	}
	rec := events.AuditRecord{
		Actor: *actor, Action: string(auth.KindPermission(kindMailbox, "webmail")), Kind: kindMailbox, Subject: mb.ID, Scope: mb.Scope,
		Outcome: events.OutcomeSuccess, Summary: "Opened " + mb.Spec.Address + " in webmail",
	}
	if cause != nil {
		rec.Outcome, rec.Reason = events.OutcomeFailed, i18n.From(cause).Message
	}
	if err := svc.Audit.Record(ctx, rec); err != nil && svc.Log != nil {
		svc.Log.Error("writing an audit record", "action", rec.Action, "error", err)
	}
}
