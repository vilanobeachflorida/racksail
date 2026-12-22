package mail

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// The software's own units, in the order they start.
var stackUnits = []string{"rspamd.service", "cyrus-imapd.service", "postfix.service"}

// PlanTransition implements modules.TransitionPlanner: turning mail off
// stops its services and keeps the mail; turning it on again starts them;
// removing it takes away what the module wrote and the users it added,
// and the mail too unless it is kept.
func (m *Module) PlanTransition(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	var plan reconcile.Plan
	ours := append(append(render.AuthUnitNames(true), render.WebmailUnitNames()...), render.ValkeyService)
	var stack []string
	for _, u := range stackUnits {
		if by, ok := req.Shared.Unit(u); !ok || by == req.Module.ID {
			stack = append(stack, u)
		}
	}
	switch {
	case req.To == modules.StateOn:
		start := []string{render.ValkeyService}
		start = append(start, stackUnits...)
		// The mail service brings its sockets. Opened one by one, the first
		// connection would start it before the rest, which systemd then
		// refuses to open.
		start = append(start, render.AuthService, render.WebmailBase+".socket")
		plan.Steps = append(plan.Steps, ControlUnits.Titled("Start the mail server", ControlUnitsInput{Names: start, Start: true}))
	case req.Remove:
		plan.Steps = append(plan.Steps, OnlyInstalled.Titled("Remove the mail service", OnlyInstalledInput{Steps: removeSteps(ours)}))
		if !req.KeepData {
			plan.Steps = append(plan.Steps, agent.RemovePath.Titled("Remove the mail settings", agent.RemovePathInput{Path: render.Generated, Recursive: true}))
			for _, d := range ownRoots {
				plan.Steps = append(plan.Steps, EmptyDir.Titled("Remove what "+d+" holds", EmptyDirInput{Dir: d}))
			}
		}
		// Purging the packages removes the files they ship, which these
		// aren't.
		plan.Steps = append(plan.Steps,
			agent.RemovePath.Titled("Remove "+render.RspamdLocalLua, agent.RemovePathInput{Path: render.RspamdLocalLua, Recursive: true}),
			RemoveWebmailSettings.Titled("Remove webmail's settings and plugin", NoInput{}))
		plan.Steps = append(plan.Steps,
			RemovePostfixFiles.Titled("Remove Racksail's files for Postfix", NoInput{}),
			agent.RemoveCertificate.Titled("Remove the mail server's own certificate", agent.CertNameInput{Name: render.OwnCertificate}))
		for _, name := range render.RspamdFiles() {
			plan.Steps = append(plan.Steps, agent.RemovePath.Titled("Remove Racksail's "+name+" for Rspamd", agent.RemovePathInput{Path: render.RspamdLocal + "/" + name}))
		}
	default:
		// Valkey stops last, once Rspamd no longer writes to it.
		stop := slices.DeleteFunc(slices.Clone(ours), func(u string) bool { return u == render.ValkeyService })
		for i := len(stack) - 1; i >= 0; i-- {
			stop = append(stop, stack[i])
		}
		stop = append(stop, render.ValkeyService)
		plan.Steps = append(plan.Steps, ControlUnits.Titled("Stop the mail server", ControlUnitsInput{Names: stop}))
	}
	return plan, nil
}

// ControlUnitsInput names units to start or stop.
type ControlUnitsInput struct {
	Names []string `json:"names" doc:"The units, in the order they are started or stopped"`
	Start bool     `json:"start,omitempty" doc:"Start them; they are stopped otherwise"`
}

// Validate implements agent.Input.
func (in ControlUnitsInput) Validate() error {
	if len(in.Names) == 0 || len(in.Names) > 32 {
		return errors.New("name between 1 and 32 units")
	}
	return nil
}

// ControlUnits starts or stops the mail server's units that are
// installed, leaving out the others, so turning mail off and on again
// works whatever the resources needed so far.
var ControlUnits = agent.Register(agent.Def[ControlUnitsInput, agent.Result]{
	Name:        "mail.ControlUnits",
	Summary:     "Start or stop the mail server",
	Description: "Starts or stops, in order, those of the units named that are installed, as turning the mail module on and off does.",
	Effects: func(in ControlUnitsInput) []system.Effect {
		action := "stop"
		if in.Start {
			action = "start"
		}
		out := make([]system.Effect, 0, len(in.Names))
		for _, n := range in.Names {
			out = append(out, system.Effect{Type: system.EffectService, Action: action, Target: n})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in ControlUnitsInput) (agent.Result, error) {
		var res agent.Result
		op := agent.StopUnit
		if in.Start {
			op = agent.StartUnit
		}
		for _, name := range in.Names {
			st, err := env.System.Units.Status(ctx, name)
			if err != nil {
				return res, err
			}
			if st.LoadState == "not-found" {
				continue
			}
			r, err := invoke[agent.Result](ctx, env, op, agent.UnitInput{Name: name})
			if err != nil {
				return res, err
			}
			if r.Changed {
				res.Changed = true
				res.Effects = append(res.Effects, r.Effects...)
			}
		}
		return res, nil
	},
})

// ownRoots are the directories the module writes outside Racksail's,
// which the agent keeps as roots of what it may write, so they stay,
// empty, when the module is removed.
var ownRoots = []string{mailauth.StateDir, render.SpoolDir, render.WebmailState, render.ValkeyState}

// EmptyDirInput names one of the module's own directories.
type EmptyDirInput struct {
	Dir string `json:"dir" enum:"/var/lib/racksail-mail,/var/spool/racksail-mail,/var/lib/racksail-webmail,/var/lib/racksail-mail-valkey" doc:"The directory"`
}

// Validate implements agent.Input.
func (in EmptyDirInput) Validate() error {
	if !slices.Contains(ownRoots, in.Dir) {
		return fmt.Errorf("%s isn't one of the mail module's directories", in.Dir)
	}
	return nil
}

// EmptyDir removes everything in one of the module's own directories.
var EmptyDir = agent.Register(agent.Def[EmptyDirInput, agent.Result]{
	Name:        "mail.EmptyDir",
	Summary:     "Empty a mail directory",
	Description: "Removes everything in one of the mail module's own directories, as removing the module with its data does; the directory stays.",
	Effects: func(in EmptyDirInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: in.Dir + "/*", Destructive: true}}
	},
	Run: func(ctx context.Context, env *agent.Env, in EmptyDirInput) (agent.Result, error) {
		var res agent.Result
		info, err := invoke[agent.PathInfo](ctx, env, agent.StatPath, agent.PathInput{Path: in.Dir})
		if err != nil || !info.Exists {
			return res, err
		}
		list, err := invoke[agent.DirListing](ctx, env, agent.ListDir, agent.PathInput{Path: in.Dir})
		if err != nil {
			return res, err
		}
		for _, e := range list.Entries {
			r, err := invoke[agent.Result](ctx, env, agent.RemovePath, agent.RemovePathInput{Path: e.Path, Recursive: true})
			if err != nil {
				return res, err
			}
			if r.Changed {
				res.Changed = true
				res.Effects = append(res.Effects, r.Effects...)
			}
		}
		return res, nil
	},
})

// removeSteps remove the module's own units and users.
func removeSteps(units []string) []agent.Step {
	var steps []agent.Step
	for _, u := range units {
		steps = append(steps, agent.RemoveUnit.Titled("Remove "+u, agent.UnitInput{Name: u}))
	}
	for _, user := range []string{render.WebmailUser, render.ValkeyUser, mailauth.ServiceUser} {
		steps = append(steps,
			agent.DeleteUser.Titled("Remove the "+user+" user", agent.DeleteUserInput{Name: user}),
			agent.DeleteGroup.Titled("Remove the "+user+" group", agent.NameInput{Name: user}),
		)
	}
	return steps
}

// Backups implements modules.BackupProvider. A mailbox's mail is the
// Cyrus mailbox and its Sieve scripts; dumping it as a Maildir is what
// restores anywhere, whatever Cyrus keeps alongside.
func (m *Module) Backups() []modules.Backup {
	mailboxPaths := func(ctx context.Context, r *store.Resource) ([]string, error) {
		mb, err := Mailbox.Decode(r)
		if err != nil {
			return nil, err
		}
		if !mailauth.ValidAddress(mb.Spec.Address) {
			return nil, fmt.Errorf("%q isn't an address", mb.Spec.Address)
		}
		return cyrusPaths(mb.Spec.Address), nil
	}
	return []modules.Backup{
		{
			Kind: kindMailbox, Paths: mailboxPaths,
			Exclude: []string{"cyrus.cache", "cyrus.squat", "*.lock"},
			Dump: func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error) {
				mb, err := Mailbox.Decode(r)
				if err != nil {
					return nil, err
				}
				return []agent.Step{ExportMaildir.Titled("Export "+mb.Spec.Address+"'s mail", ExportMaildirInput{Address: mb.Spec.Address, Dir: dir + "/maildir"})}, nil
			},
			Restore: func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error) {
				mb, err := Mailbox.Decode(r)
				if err != nil {
					return nil, err
				}
				return []agent.Step{ImportMaildir.Titled("Restore "+mb.Spec.Address+"'s mail", ImportMaildirInput{Address: mb.Spec.Address, Path: dir + "/maildir"})}, nil
			},
		},
		{
			Kind: kindWebmail,
			Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
				return []string{render.WebmailState}, nil
			},
			Exclude: []string{"temp/*", "logs/*"},
		},
	}
}

// HealthChecks implements modules.HealthProvider: the services that are
// installed must run.
func (m *Module) HealthChecks() []modules.HealthCheck {
	check := func(unit string) func(ctx context.Context, svc *modules.Services) error {
		return func(ctx context.Context, svc *modules.Services) error {
			if svc == nil || svc.Agent == nil {
				return nil
			}
			st, err := agent.UnitStatus.Call(ctx, svc.Agent, agent.UnitStatusInput{Name: unit}, agent.CallOptions{})
			if err != nil {
				return err
			}
			if st.LoadState == "not-found" || st.LoadState == "" {
				return nil
			}
			if st.ActiveState != "active" {
				return fmt.Errorf("%s is %s", unit, st.ActiveState)
			}
			return nil
		}
	}
	return []modules.HealthCheck{
		{Name: "postfix", Check: check("postfix.service")},
		{Name: "cyrus", Check: check("cyrus-imapd.service")},
		{Name: "rspamd", Check: check("rspamd.service")},
		{Name: "valkey", Check: check(render.ValkeyService)},
		{Name: "service", Check: check(render.AuthService)},
	}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: kindDomain, Description: "A domain that receives mail. Creating one sets up the mail server, its DNS records and DKIM signing.",
			Examples: []string{"Set up mail for example.com", "Send mail for example.com through our relay"}},
		{Kind: kindDomain, Action: "rotate_dkim", Description: "Publishes a new DKIM key, then signs with it at the next rotation.",
			Examples: []string{"Rotate example.com's DKIM key"}},
		{Kind: kindMailbox, Description: "A mailbox at a mail domain, with its password, quota and spam settings.",
			Examples: []string{"Create a mailbox jo@example.com with a 2 GB quota", "Suspend jo@example.com"}},
		{Kind: kindMailbox, Action: "release_quarantined", Description: "Delivers messages the spam filter held for the mailbox.",
			Examples: []string{"Release the quarantined mail for jo@example.com"}},
		{Kind: kindAlias, Description: "An address that delivers to other addresses, here or elsewhere; a forwarder when they are elsewhere.",
			Examples: []string{"Forward sales@example.com to jo@example.com and sam@example.org"}},
		{Kind: kindAutoresponder, Description: "An automatic reply, such as while someone is away, between two dates if given.",
			Examples: []string{"Turn on an out-of-office reply for jo@example.com until Monday"}},
		{Kind: kindFilter, Description: "A rule that files, forwards or discards a mailbox's incoming mail, as a Sieve script.",
			Examples: []string{"Move mail from newsletters@example.org into the Newsletters folder for jo@example.com"}},
		{Kind: kindAppPassword, Description: "A password for one mail program or device, which can be revoked on its own.",
			Examples: []string{"Make an app password for jo@example.com's phone"}},
		{Kind: kindImport, Description: "Copies mail from another server over IMAP, or from a Maildir, into a mailbox.",
			Examples: []string{"Copy jo@example.com's mail from imap.oldhost.example"}},
		{Kind: kindServer, Description: "The mail server's settings: hostname, relay, limits and spam filtering.",
			Examples: []string{"Send all outgoing mail through smtp.relay.example on port 587", "Flush the mail queue"}},
		{Kind: kindWebmail, Description: "Roundcube webmail, with single sign-on from the panel.",
			Examples: []string{"Turn on webmail at mail.example.com"}},
	}
}

// InboxSources implements modules.InboxProvider: a queue that backs up
// and mail held in quarantine need someone's attention.
func (m *Module) InboxSources(svc *modules.Services) []inbox.Registration {
	m.bind(svc)
	return []inbox.Registration{{
		Name: "mail", Owner: "mail",
		// Its item about a backlog lasts as long as the backlog, and stands
		// for the event that told of it.
		Covers: []string{EventQueueBacklog},
		Source: inbox.SourceFunc(func(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
			data, checked := m.watch.get()
			if checked.IsZero() || time.Since(checked) > time.Hour {
				return nil, nil
			}
			access := inbox.Access{Permission: auth.KindPermission(kindServer, "read"), Scope: store.ServerScope()}
			docs := inbox.Action{Type: inbox.ActionDocs, Title: "Read about mail", Target: "modules/mail"}
			var items []inbox.Item
			if data.Deferred >= backlog {
				items = append(items, inbox.Item{
					ID: "mail.queue_backlog", Category: inbox.CategoryAlert, Severity: events.SeverityWarning, Code: "queue_backlog",
					Params: map[string]string{"count": fmt.Sprint(data.Deferred)}, Title: "Mail is waiting to be sent",
					Message: fmt.Sprintf("%d messages failed to go out and wait to be tried again. The message trace says why.", data.Deferred),
					Time:    checked, Kind: kindServer, Scope: store.ServerScope(), Actions: []inbox.Action{docs}, Source: "mail",
					Version: fmt.Sprint(data.Deferred / backlog), Access: access,
				})
			}
			if data.Held > 0 {
				items = append(items, inbox.Item{
					ID: "mail.quarantine_held", Category: inbox.CategoryAlert, Severity: events.SeverityNotice, Code: "quarantine_held",
					Params: map[string]string{"count": fmt.Sprint(data.Held)}, Title: "Mail is held in quarantine",
					Message: fmt.Sprintf("The spam filter held %d messages. Release those that aren't spam, or delete them.", data.Held),
					Time:    checked, Kind: kindServer, Scope: store.ServerScope(), Actions: []inbox.Action{docs}, Source: "mail",
					Version: fmt.Sprint(data.Held), Access: access,
				})
			}
			return items, nil
		}),
		Active: func() bool { return m.services() != nil },
	}}
}
