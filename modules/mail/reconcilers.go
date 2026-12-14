package mail

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// run carries out a plan's steps and sets the phase and the Ready
// condition from how it went, as reconcile.ApplySteps does, returning what
// the steps answered.
func run(ctx context.Context, generation int64, plan reconcile.Plan, ex reconcile.Executor, st *store.Status) ([]agent.StepResult, error) {
	results, err := ex.Run(ctx, plan.Steps)
	now := time.Now()
	st.ObservedGeneration = generation
	if err != nil {
		e := i18n.From(err)
		st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "ApplyFailed", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: generation}, now)
		return results, err
	}
	st.Phase, st.Message, st.Code, st.Params = store.PhaseReady, "", "", nil
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Applied", ObservedGeneration: generation}, now)
	return results, nil
}

// outputOf finds the answer of the last step of an operation.
func outputOf[Out any](results []agent.StepResult, op string) (Out, bool) {
	var out Out
	for i := len(results) - 1; i >= 0; i-- {
		if results[i].Step.Op == op && len(results[i].Output) > 0 {
			if json.Unmarshal(results[i].Output, &out) == nil {
				return out, true
			}
		}
	}
	return out, false
}

// waiting marks a resource that waits for something else, without failing.
func waiting(st *store.Status, generation int64, reason, message string) {
	st.ObservedGeneration = generation
	st.Phase, st.Message, st.Code, st.Params = store.PhasePending, message, "", nil
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: reason, Message: message, ObservedGeneration: generation}, time.Now())
}

// The mail server, a singleton the first domain creates.

type serverReconciler struct{ m *Module }

func (r *serverReconciler) Plan(ctx context.Context, obj *store.Object[ServerSpec, ServerStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{}, nil
	}
	domains, err := exists(ctx, req.Read, kindDomain)
	if err != nil || !domains {
		return reconcile.Plan{}, err
	}
	mailboxes, err := exists(ctx, req.Read, kindMailbox)
	if err != nil {
		return reconcile.Plan{}, err
	}
	p, err := r.m.newPlan(ctx, req)
	if err != nil {
		return reconcile.Plan{}, err
	}
	p.choosesCertificate = true
	need := parts{postfix: true, rspamd: true, cyrus: mailboxes}
	steps, err := p.baseSteps(need)
	if err != nil {
		return reconcile.Plan{}, err
	}
	return reconcile.Plan{Steps: steps, Effects: p.effects, Checks: baseChecks(need)}, nil
}

func (r *serverReconciler) Apply(ctx context.Context, obj *store.Object[ServerSpec, ServerStatus], plan reconcile.Plan, ex reconcile.Executor) (ServerStatus, error) {
	st := obj.Status
	if len(plan.Steps) == 0 && !obj.Deleted() {
		waiting(&st.Status, obj.Generation, "NoDomains", "The mail server is set up with the first mail domain.")
		return st, nil
	}
	_, err := run(ctx, obj.Generation, plan, ex, &st.Status)
	svc := r.m.services()
	if svc == nil {
		return st, err
	}
	// The other plans keep to the certificate recorded here, so it is
	// recorded even when a step failed, as the configuration may name it
	// already.
	p := &planEnv{m: r.m, ctx: ctx, rd: svc.Store, secrets: svc.Secrets, server: obj, spec: effectiveServer(obj.Spec), choosesCertificate: true}
	st.Certificate = p.certificate()
	if err != nil {
		return st, err
	}
	if !obj.Deleted() {
		owner := capabilities.Owner{ID: obj.ID, Kind: kindServer, Scope: store.ServerScope()}
		now := time.Now()
		since := zonesSince(obj.Status.ZonesCheckedAt, obj.Status.Status, obj.CreatedAt, now)
		st.ZonesCheckedAt = &now
		if err := r.m.fillRecords(ctx, "Add the mail hostname's records to the zones made after it", owner, r.m.hostRecords(ctx, svc.Store, obj.Spec), since); err != nil {
			// Asked about again next time.
			st.ZonesCheckedAt = &since
			if ctx.Err() == nil && svc.Log != nil {
				svc.Log.Warn("adding the mail hostname's records to the zones that hold none of them", "error", err)
			}
		}
	}
	st.Hostname = hostnameOf(p.spec, r.m.cachedFacts(ctx))
	st.Services = r.m.serviceStates(ctx)
	if err := r.m.setServerRoutes(ctx, obj); err != nil {
		return st, err
	}
	return st, nil
}

// PlanAction plans the actions on the queue. They change no settings and
// do their work once applied, when the answer counts what they reached.
func (r *serverReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	effect := system.Effect{Type: system.EffectService, Action: req.Action, Target: "postfix.service", Detail: "the mail queue"}
	switch req.Action {
	case "learn_messages":
		var in LearnInput
		if err := json.Unmarshal(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		for _, id := range in.IDs {
			if !queueIDPattern.MatchString(id) {
				return reconcile.ActionPlan{}, ErrNotQuarantine.New("id", id)
			}
		}
		effect := system.Effect{Type: system.EffectService, Action: "learn", Target: "rspamd.service", Detail: fmt.Sprintf("%d held messages as %s", len(in.IDs), in.As)}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: []system.Effect{effect}}}, nil
	case "flush_queue", "hold_messages", "release_messages", "delete_messages", "send_test":
		if req.Action == "send_test" {
			var in SendTestInput
			if err := json.Unmarshal(req.Input, &in); err != nil || !mailauth.ValidAddress(strings.ToLower(in.To)) || in.From != "" && !mailauth.ValidAddress(in.From) {
				return reconcile.ActionPlan{}, i18n.Invalid(field("input.to", "use an email address in lowercase"))
			}
			effect.Detail = "a test message to " + in.To
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: []system.Effect{effect}}}, nil
	}
	return reconcile.ActionPlan{}, fmt.Errorf("mail.server has no action %s", req.Action)
}

// ApplyAction carries out an action on the queue through the agent.
func (r *serverReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	svc := r.m.services()
	if svc == nil {
		return nil, ErrNoSeed.New()
	}
	if req.Action == "learn_messages" {
		var in LearnInput
		if err := json.Unmarshal(req.Input, &in); err != nil {
			return nil, err
		}
		held, err := r.m.quarantined(ctx, "")
		if err != nil {
			return nil, err
		}
		for _, id := range in.IDs {
			if !slices.ContainsFunc(held, func(m QueuedMessage) bool { return m.ID == id }) {
				return nil, ErrNotHeld.New("id", id)
			}
		}
		res, err := Learn.Call(ctx, svc.Agent, LearnFromInput(in), agent.CallOptions{Owner: req.Resource.ID})
		if err != nil {
			return nil, err
		}
		return QueueOutput{Messages: res.Messages}, nil
	}
	if req.Action == "send_test" {
		var in SendTestInput
		if err := json.Unmarshal(req.Input, &in); err != nil {
			return nil, err
		}
		hostname := hostnameOf(effectiveServer(ServerSpec{}), r.m.cachedFacts(ctx))
		if obj, err := Server.Decode(req.Resource); err == nil {
			hostname = hostnameOf(effectiveServer(obj.Spec), r.m.cachedFacts(ctx))
		}
		from := in.From
		if from == "" {
			from = "racksail@" + hostname
		}
		id := store.NewID("msg")
		msgID := strings.ReplaceAll(string(id), "_", "-") + "@" + hostname
		if _, err := SendTest.Call(ctx, svc.Agent, SendMessageInput{From: from, To: strings.ToLower(in.To), MessageID: msgID, Hostname: hostname}, agent.CallOptions{Owner: req.Resource.ID}); err != nil {
			return nil, err
		}
		return SendTestOutput{MessageID: msgID}, nil
	}
	var in QueueInput
	if len(req.Input) > 0 {
		if err := json.Unmarshal(req.Input, &in); err != nil {
			return nil, err
		}
	}
	action := map[string]string{"flush_queue": "flush", "hold_messages": "hold", "release_messages": "release", "delete_messages": "delete"}[req.Action]
	res, err := QueueAction.Call(ctx, svc.Agent, QueueActionInput{Action: action, IDs: in.IDs}, agent.CallOptions{Owner: req.Resource.ID})
	if err != nil {
		return nil, err
	}
	return QueueOutput{Messages: res.Messages}, nil
}

// Mail domains.

type domainReconciler struct{ m *Module }

// selectors are a domain's published DKIM selectors with their states.
func selectors(d DomainSpec) []DKIMKey {
	if d.DKIM.Mode == "off" {
		return nil
	}
	var out []DKIMKey
	add := func(sel, state string) {
		if sel != "" && !slices.ContainsFunc(out, func(k DKIMKey) bool { return k.Selector == sel }) {
			out = append(out, DKIMKey{Selector: sel, Algorithm: dkimAlgorithm(d), State: state})
		}
	}
	add(d.DKIM.Selector, "signing")
	add(d.DKIM.Next, "published")
	add(d.DKIM.Previous, "retiring")
	return out
}

func dkimAlgorithm(d DomainSpec) string {
	if d.DKIM.Algorithm == "" {
		return "rsa"
	}
	return d.DKIM.Algorithm
}

func dkimBits(d DomainSpec) int {
	if dkimAlgorithm(d) == "ed25519" {
		return 0
	}
	if d.DKIM.Bits == 0 {
		return defaultDKIMBits
	}
	return d.DKIM.Bits
}

// accountOf reads the account a resource belongs to.
func accountOf(ctx context.Context, rd store.Reader, scope store.Scope) (mailauth.Account, error) {
	acct := mailauth.Account{ID: string(scope.ID)}
	if scope.Level != store.ScopeAccount {
		return acct, nil
	}
	res, err := rd.Get(ctx, scope.ID)
	if err != nil {
		return acct, nil
	}
	var spec struct {
		Slug string `json:"slug"`
	}
	var status struct {
		UID int `json:"uid"`
	}
	_ = json.Unmarshal(res.Spec, &spec)
	_ = json.Unmarshal(res.Status, &status)
	acct.Slug, acct.UID = spec.Slug, status.UID
	return acct, nil
}

// otherDomains reports whether an account has mail domains besides one.
func otherDomains(ctx context.Context, rd store.Reader, scope store.Scope, self store.ID) (bool, error) {
	list, _, err := Domain.List(ctx, rd, store.Query{Scope: &scope, Limit: store.MaxLimit})
	if err != nil {
		return false, err
	}
	for _, d := range list {
		if d.ID != self && !d.Deleted() {
			return true, nil
		}
	}
	return false, nil
}

func (r *domainReconciler) Plan(ctx context.Context, obj *store.Object[DomainSpec, DomainStatus], req reconcile.Request) (reconcile.Plan, error) {
	d := obj.Spec
	name := d.Name
	acctFile := mailauth.AccountFile(dbDir, string(obj.Scope.ID))
	cleanup := []agent.Step{
		agent.RemovePath.Titled("Remove "+name+" from the mail service", agent.RemovePathInput{Path: mailauth.DomainFile(dbDir, name)}),
		agent.RemovePath.Titled("Stop signing for "+name, agent.RemovePathInput{Path: render.DKIMSelectorsDir + "/" + name}),
		agent.RemovePath.Titled("Forget "+name+"'s account", agent.RemovePathInput{Path: render.DomainOwnersDir + "/" + name}),
		PruneFiles.Titled("Remove "+name+"'s DKIM keys", PruneFilesInput{Dir: render.DKIMDir, Prefix: name + ".", Suffix: ".key"}),
	}
	if obj.Deleted() {
		others, err := otherDomains(ctx, req.Read, obj.Scope, obj.ID)
		if err != nil {
			return reconcile.Plan{}, err
		}
		if !others && obj.Scope.Level == store.ScopeAccount {
			cleanup = append(cleanup, agent.RemovePath.Titled("Forget the account", agent.RemovePathInput{Path: acctFile}))
		}
		return reconcile.Plan{Steps: r.m.whenInstalled(ctx, req, append(cleanup,
			AssembleMap.Titled("Assemble the DKIM selectors", AssembleMapInput{Dir: render.DKIMSelectorsDir, Out: render.DKIMSelectors}),
			AssembleMap.Titled("Assemble the domains' accounts", AssembleMapInput{Dir: render.DomainOwnersDir, Out: render.DomainOwners}),
		))}, nil
	}
	p, err := r.m.newPlan(ctx, req)
	if err != nil {
		return reconcile.Plan{}, err
	}
	mailboxes, err := exists(ctx, req.Read, kindMailbox)
	if err != nil {
		return reconcile.Plan{}, err
	}
	need := parts{postfix: true, rspamd: true, cyrus: mailboxes}
	steps, err := p.baseSteps(need)
	if err != nil {
		return reconcile.Plan{}, err
	}
	entry := mailauth.Domain{Name: name, ID: string(obj.ID), Account: string(obj.Scope.ID), Suspended: d.Suspended, CatchAll: d.CatchAll, PerHour: d.SendPerHour}
	switch a, ok, named := ownOutbound(r.m.mailAddresses(ctx, req.Read), d, obj.Scope); {
	case ok:
		entry.Transport = transportName(a.IP.String()) + ":"
	case named:
		return reconcile.Plan{}, ErrAddressInUse.New("address", d.OutboundAddress)
	}
	if entry.Relay, err = p.relay(d.Relay); err != nil {
		return reconcile.Plan{}, err
	}
	domainJSON, _ := json.MarshalIndent(entry, "", "  ")
	acct, err := accountOf(ctx, req.Read, obj.Scope)
	if err != nil {
		return reconcile.Plan{}, err
	}
	acct.PerHour = p.spec.Limits.AccountPerHour
	acctJSON, _ := json.MarshalIndent(acct, "", "  ")
	files := []ConfigFile{file(mailauth.DomainFile(dbDir, name), domainJSON, 0o640, ownerDB)}
	if obj.Scope.Level == store.ScopeAccount {
		files = append(files, file(acctFile, acctJSON, 0o640, ownerDB))
	}
	steps = append(steps, writeConfig("Give "+name+" to the mail service", files, nil, nil))

	// DKIM: every published selector's key, and the one that signs.
	var keep []string
	var keyFiles []ConfigFile
	for _, k := range selectors(d) {
		key, err := r.m.dkimKeyFor(ctx, req.Secrets, obj.ID, k.Selector, dkimAlgorithm(d), dkimBits(d))
		if err != nil {
			return reconcile.Plan{}, err
		}
		keyFiles = append(keyFiles, file(render.DKIMKeyPath(name, k.Selector), key.Private, 0o640, ownerRspamd))
		keep = append(keep, name+"."+k.Selector+".key")
	}
	if len(keyFiles) > 0 {
		steps = append(steps,
			writeConfig("Keep "+name+"'s DKIM keys", keyFiles, nil, nil),
			writeConfig("Sign "+name+"'s mail", []ConfigFile{file(render.DKIMSelectorsDir+"/"+name, render.MapEntry(name, d.DKIM.Selector), 0o640, ownerRspamd)}, nil, nil))
	} else {
		steps = append(steps, agent.RemovePath.Titled("Stop signing for "+name, agent.RemovePathInput{Path: render.DKIMSelectorsDir + "/" + name}))
	}
	steps = append(steps, PruneFiles.Titled("Remove "+name+"'s retired DKIM keys", PruneFilesInput{Dir: render.DKIMDir, Prefix: name + ".", Suffix: ".key", Keep: keep}))
	owner := []ConfigFile{file(render.DomainOwnersDir+"/"+name, render.MapEntry(name, ownerName(acct)), 0o644, system.Owner{})}
	steps = append(steps,
		writeConfig("Tell Rspamd whose domain "+name+" is", owner, nil, nil),
		AssembleMap.Titled("Assemble the DKIM selectors", AssembleMapInput{Dir: render.DKIMSelectorsDir, Out: render.DKIMSelectors}),
		AssembleMap.Titled("Assemble the domains' accounts", AssembleMapInput{Dir: render.DomainOwnersDir, Out: render.DomainOwners}),
	)
	return reconcile.Plan{Steps: steps, Effects: p.effects, Checks: baseChecks(need)}, nil
}

// ownerName names an account in Rspamd's maps: its slug, which is its
// Linux user's name, or its ID until it has one; what belongs to no
// account is the server's.
func ownerName(a mailauth.Account) string {
	if a.Slug != "" {
		return a.Slug
	}
	if a.ID != "" {
		return a.ID
	}
	return render.ServerOwner
}

func (r *domainReconciler) Apply(ctx context.Context, obj *store.Object[DomainSpec, DomainStatus], plan reconcile.Plan, ex reconcile.Executor) (DomainStatus, error) {
	st := obj.Status
	if _, err := run(ctx, obj.Generation, plan, ex, &st.Status); err != nil {
		return st, err
	}
	if obj.Deleted() {
		r.m.deleteRoutes(ctx, obj.ID)
		return st, nil
	}
	svc := r.m.services()
	if svc == nil {
		return st, nil
	}
	info, err := r.m.domainDNS(ctx, svc.Store, svc.Secrets, obj)
	if err != nil {
		return st, err
	}
	if obj.Spec.DNS != "manual" {
		owner := capabilities.Owner{ID: obj.ID, Kind: obj.Kind, Scope: obj.Scope}
		title := "Add the records of " + obj.Spec.Name + " to the zones made after it"
		now := time.Now()
		since := zonesSince(obj.Status.ZonesCheckedAt, obj.Status.Status, obj.CreatedAt, now)
		st.ZonesCheckedAt = &now
		if err := r.m.fillRecords(ctx, title, owner, dnsRecords(render.Records(info.dns)), since); err != nil {
			// Asked about again next time.
			st.ZonesCheckedAt = &since
			if ctx.Err() == nil && svc.Log != nil {
				svc.Log.Warn("adding a mail domain's records to the zones that hold none of them", "domain", obj.Spec.Name, "error", err)
			}
		}
	}
	st.DKIM = info.keys
	st.MTASTSID = info.dns.MTASTSID
	st.Records = r.m.expectedRecords(ctx, svc.Store, obj, info.dns)
	st.RotationDue = obj.Spec.DKIM.RotateEveryDays > 0 && !obj.Spec.DKIM.RotatedAt.IsZero() &&
		time.Since(obj.Spec.DKIM.RotatedAt) > time.Duration(obj.Spec.DKIM.RotateEveryDays)*24*time.Hour
	mail := r.m.mailAddresses(ctx, svc.Store)
	st.Outbound, st.Elsewhere = "", namedElsewhere(mail, obj.Spec, obj.Scope)
	if a, ok := outboundOf(mail, obj.Spec, obj.Scope); ok {
		st.Outbound = a.IP.Unmap().String()
	}
	if err := r.m.setDomainRoutes(ctx, obj); err != nil {
		return st, err
	}
	return st, nil
}

// PlanAction rotates, retires and suspends.
func (r *domainReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Domain.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	d := obj.Spec
	switch req.Action {
	case "rotate_dkim":
		if d.DKIM.Mode == "off" {
			return reconcile.ActionPlan{}, i18n.Invalid(field("spec.dkim.mode", "turn DKIM signing on to rotate its key"))
		}
		if d.DKIM.Next == "" {
			d.DKIM.Next = nextSelector(d.DKIM)
		} else {
			d.DKIM.Previous, d.DKIM.Selector, d.DKIM.Next = d.DKIM.Selector, d.DKIM.Next, ""
		}
		d.DKIM.RotatedAt = time.Now().UTC().Truncate(time.Second)
	case "retire_dkim":
		d.DKIM.Previous = ""
	case "suspend":
		d.Suspended = true
	case "unsuspend":
		d.Suspended = false
	default:
		return reconcile.ActionPlan{}, fmt.Errorf("mail.domain has no action %s", req.Action)
	}
	spec, err := json.Marshal(d)
	return reconcile.ActionPlan{Spec: spec}, err
}

// ApplyAction says what a rotation left.
func (r *domainReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	if req.Action != "rotate_dkim" {
		return nil, nil
	}
	obj, err := Domain.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	return RotateOutput{Signing: obj.Spec.DKIM.Selector, Published: obj.Spec.DKIM.Next}, nil
}

// nextSelector names the selector after a domain's current ones: rs1,
// rs2 and so on.
func nextSelector(k DKIMSettings) string {
	n := 1
	for _, sel := range []string{k.Selector, k.Next, k.Previous} {
		var v int
		if _, err := fmt.Sscanf(sel, "rs%d", &v); err == nil && v >= n {
			n = v + 1
		}
	}
	return fmt.Sprintf("rs%d", n)
}

// Mailboxes.

type mailboxReconciler struct{ m *Module }

// quotaKB is a mailbox's quota, from its own setting or its domain's.
func quotaKB(mb MailboxSpec, d *store.Object[DomainSpec, DomainStatus]) int64 {
	switch {
	case mb.NoQuota:
		return 0
	case mb.QuotaMB > 0:
		return int64(mb.QuotaMB) * 1024
	case d != nil && d.Spec.DefaultQuotaMB > 0:
		return int64(d.Spec.DefaultQuotaMB) * 1024
	}
	return 0
}

func (r *mailboxReconciler) Plan(ctx context.Context, obj *store.Object[MailboxSpec, MailboxStatus], req reconcile.Request) (reconcile.Plan, error) {
	mb := obj.Spec
	address := obj.Status.Address
	if address == "" {
		address = mb.Address
	}
	if obj.Deleted() {
		return reconcile.Plan{Steps: r.m.whenInstalled(ctx, req, []agent.Step{
			DeleteMailbox.Titled("Remove "+address+" and its mail", MailboxInput{Address: address}),
			agent.RemovePath.Titled("Remove "+address+" from the mail service", agent.RemovePathInput{Path: mailboxDir(address), Recursive: true}),
		})}, nil
	}
	p, err := r.m.newPlan(ctx, req)
	if err != nil {
		return reconcile.Plan{}, err
	}
	need := parts{postfix: true, rspamd: true, cyrus: true}
	steps, err := p.baseSteps(need)
	if err != nil {
		return reconcile.Plan{}, err
	}
	d, err := domainOf(ctx, req.Read, obj.Scope, mb.Address)
	if err != nil {
		return reconcile.Plan{}, err
	}
	hash, err := r.m.mailboxHash(ctx, req.Secrets, mb)
	if err != nil {
		return reconcile.Plan{}, err
	}
	entry := mailauth.Mailbox{
		Address: mb.Address, ID: string(obj.ID), Account: string(obj.Scope.ID), Hash: hash, Suspended: mb.Suspended,
		PerHour: mb.SendPerHour, Forward: mb.ForwardTo, DropCopy: mb.KeepCopy == "no",
	}
	data, _ := json.MarshalIndent(entry, "", "  ")
	if address != mb.Address {
		steps = append(steps, agent.RemovePath.Titled("Forget the mailbox's old address", agent.RemovePathInput{Path: mailboxDir(address), Recursive: true}))
	}
	steps = append(steps,
		dir(mailboxDir(mb.Address), 0o750, ownerDB),
		writeConfig("Give "+mb.Address+" to the mail service", []ConfigFile{file(mailauth.MailboxFile(dbDir, mb.Address), data, 0o640, ownerDB)}, nil, nil),
	)
	if address != mb.Address {
		// App passwords move with the mailbox.
		apps, err := appPasswordsOf(ctx, req.Read, obj.ID)
		if err != nil {
			return reconcile.Plan{}, err
		}
		for _, a := range apps {
			s, err := r.m.appPasswordFile(ctx, req.Secrets, mb.Address, a)
			if err != nil {
				return reconcile.Plan{}, err
			}
			steps = append(steps, s)
		}
	}
	renameFrom := ""
	if address != mb.Address {
		renameFrom = address
	}
	steps = append(steps, EnsureMailbox.Titled("Make "+mb.Address+" in Cyrus IMAP", EnsureMailboxInput{Address: mb.Address, QuotaKB: quotaKB(mb, d), RenameFrom: renameFrom}))
	sieve, err := r.m.sieveStep(ctx, req.Read, obj, "")
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps = append(steps, sieve, MailboxUsage.Titled("Read "+mb.Address+"'s usage", UsageInput{Addresses: []string{mb.Address}}))
	return reconcile.Plan{Steps: steps, Effects: p.effects, Checks: baseChecks(need)}, nil
}

// mailboxHash is the hash the mail service checks a mailbox's password
// against: of its password, or the one carried over from another server.
func (m *Module) mailboxHash(ctx context.Context, r secrets.Reader, mb MailboxSpec) (string, error) {
	if mb.Password != "" {
		return m.hashPassword(ctx, r, mb.Password)
	}
	if mb.PasswordHash != "" {
		v, err := r.Get(ctx, secrets.Ref(mb.PasswordHash))
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(v)), nil
	}
	return "", nil
}

func (r *mailboxReconciler) Apply(ctx context.Context, obj *store.Object[MailboxSpec, MailboxStatus], plan reconcile.Plan, ex reconcile.Executor) (MailboxStatus, error) {
	st := obj.Status
	results, err := run(ctx, obj.Generation, plan, ex, &st.Status)
	if err != nil {
		return st, err
	}
	if obj.Deleted() {
		return st, nil
	}
	st.Address = obj.Spec.Address
	if usage, ok := outputOf[Usage](results, MailboxUsage.Name()); ok {
		if u, ok := usage.Mailboxes[obj.Spec.Address]; ok {
			st.UsedBytes, st.QuotaBytes = u.UsedKB*1024, u.LimitKB*1024
		}
		if t, ok := usage.Stats.Logins[obj.Spec.Address]; ok {
			st.LastLogin = t
		}
	}
	return st, nil
}

// quarantined reads the held messages of the queue that are for a
// mailbox.
func (m *Module) quarantined(ctx context.Context, address string) ([]QueuedMessage, error) {
	svc := m.services()
	if svc == nil {
		return nil, ErrNoSeed.New()
	}
	q, err := ListQueue.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	var out []QueuedMessage
	for _, msg := range q.Messages {
		if msg.Queue != "hold" {
			continue
		}
		if address == "" || slices.ContainsFunc(msg.Recipients, func(r QueuedRecipient) bool { return strings.EqualFold(r.Address, address) }) {
			out = append(out, msg)
		}
	}
	return out, nil
}

// PlanAction checks the quarantine actions and suspends.
func (r *mailboxReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Mailbox.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	switch req.Action {
	case "suspend", "unsuspend":
		spec := obj.Spec
		spec.Suspended = req.Action == "suspend"
		data, err := json.Marshal(spec)
		return reconcile.ActionPlan{Spec: data}, err
	case "release_quarantined", "delete_quarantined", "learn":
		var in struct {
			IDs []string `json:"ids"`
		}
		if err := json.Unmarshal(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		for _, id := range in.IDs {
			if !queueIDPattern.MatchString(id) {
				return reconcile.ActionPlan{}, ErrNotQuarantine.New("id", id)
			}
		}
		effect := system.Effect{Type: system.EffectService, Action: req.Action, Target: "postfix.service", Detail: fmt.Sprintf("%d held messages for %s", len(in.IDs), obj.Spec.Address)}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: []system.Effect{effect}}}, nil
	}
	return reconcile.ActionPlan{}, fmt.Errorf("mail.mailbox has no action %s", req.Action)
}

// ApplyAction releases, deletes or learns from the mailbox's held
// messages, once each is checked to be held for the mailbox.
func (r *mailboxReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	if req.Action == "suspend" || req.Action == "unsuspend" {
		return nil, nil
	}
	obj, err := Mailbox.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	var in struct {
		IDs []string `json:"ids"`
		As  string   `json:"as"`
	}
	if err := json.Unmarshal(req.Input, &in); err != nil {
		return nil, err
	}
	held, err := r.m.quarantined(ctx, obj.Spec.Address)
	if err != nil {
		return nil, err
	}
	for _, id := range in.IDs {
		if !slices.ContainsFunc(held, func(m QueuedMessage) bool { return m.ID == id }) {
			return nil, ErrNotQuarantine.New("id", id)
		}
	}
	svc := r.m.services()
	opts := agent.CallOptions{Owner: obj.ID}
	switch req.Action {
	case "learn":
		res, err := Learn.Call(ctx, svc.Agent, LearnFromInput{IDs: in.IDs, As: in.As}, opts)
		if err != nil {
			return nil, err
		}
		return QueueOutput{Messages: res.Messages}, nil
	default:
		action := map[string]string{"release_quarantined": "release", "delete_quarantined": "delete"}[req.Action]
		res, err := QueueAction.Call(ctx, svc.Agent, QueueActionInput{Action: action, IDs: in.IDs}, opts)
		if err != nil {
			return nil, err
		}
		return QueueOutput{Messages: res.Messages}, nil
	}
}

// Aliases and forwarders.

type aliasReconciler struct{ m *Module }

func (r *aliasReconciler) Plan(ctx context.Context, obj *store.Object[AliasSpec, AliasStatus], req reconcile.Request) (reconcile.Plan, error) {
	a := obj.Spec
	if obj.Deleted() {
		return reconcile.Plan{Steps: r.m.whenInstalled(ctx, req, []agent.Step{
			agent.RemovePath.Titled("Remove "+a.Address+" from the mail service", agent.RemovePathInput{Path: mailauth.AliasFile(dbDir, a.Address)}),
		})}, nil
	}
	data, _ := json.MarshalIndent(mailauth.Alias{Address: a.Address, ID: string(obj.ID), Account: string(obj.Scope.ID), Destinations: a.Destinations}, "", "  ")
	_, domain, _ := mailauth.SplitAddress(a.Address)
	return reconcile.Plan{Steps: []agent.Step{
		dir(dbDir+"/aliases/"+domain, 0o750, ownerDB),
		writeConfig("Give "+a.Address+" to the mail service", []ConfigFile{file(mailauth.AliasFile(dbDir, a.Address), data, 0o640, ownerDB)}, nil, nil),
	}}, nil
}

func (r *aliasReconciler) Apply(ctx context.Context, obj *store.Object[AliasSpec, AliasStatus], plan reconcile.Plan, ex reconcile.Executor) (AliasStatus, error) {
	st := obj.Status
	if _, err := run(ctx, obj.Generation, plan, ex, &st.Status); err != nil {
		return st, err
	}
	st.Forwarder = false
	if svc := r.m.services(); svc != nil {
		for _, d := range obj.Spec.Destinations {
			if _, domain, ok := mailauth.SplitAddress(d); ok {
				list, _, err := Domain.List(ctx, svc.Store, store.Query{Index: map[string]string{"name": domain}, Limit: 1})
				if err == nil && len(list) == 0 {
					st.Forwarder = true
				}
			}
		}
	}
	return st, nil
}

// Automatic replies and filters, which are Sieve scripts.

// mailboxFor reads the mailbox a script belongs to.
func mailboxFor(ctx context.Context, rd store.Reader, id store.ID) (*store.Object[MailboxSpec, MailboxStatus], error) {
	mb, err := Mailbox.Get(ctx, rd, id)
	if err != nil {
		return nil, err
	}
	return mb, nil
}

type autoresponderReconciler struct{ m *Module }

func (r *autoresponderReconciler) Plan(ctx context.Context, obj *store.Object[AutoresponderSpec, ScriptStatus], req reconcile.Request) (reconcile.Plan, error) {
	mb, err := mailboxFor(ctx, req.Read, obj.Spec.Mailbox)
	if err != nil || mb.Deleted() {
		// The mailbox's own removal takes its scripts.
		return reconcile.Plan{}, nil
	}
	step, err := r.m.sieveStep(ctx, req.Read, mb, "")
	if err != nil {
		return reconcile.Plan{}, err
	}
	return reconcile.Plan{Steps: r.m.whenInstalled(ctx, req, []agent.Step{step})}, nil
}

func (r *autoresponderReconciler) Apply(ctx context.Context, obj *store.Object[AutoresponderSpec, ScriptStatus], plan reconcile.Plan, ex reconcile.Executor) (ScriptStatus, error) {
	return r.m.applyScript(ctx, obj.Generation, plan, ex, obj.Status)
}

type filterReconciler struct{ m *Module }

func (r *filterReconciler) Plan(ctx context.Context, obj *store.Object[FilterSpec, ScriptStatus], req reconcile.Request) (reconcile.Plan, error) {
	mb, err := mailboxFor(ctx, req.Read, obj.Spec.Mailbox)
	if err != nil || mb.Deleted() {
		return reconcile.Plan{}, nil
	}
	remove := ""
	if obj.Deleted() || strings.TrimSpace(obj.Spec.Script) == "" || obj.Spec.Disabled {
		remove = render.SieveFilterScript(string(obj.ID))
	}
	step, err := r.m.sieveStep(ctx, req.Read, mb, remove)
	if err != nil {
		return reconcile.Plan{}, err
	}
	return reconcile.Plan{Steps: r.m.whenInstalled(ctx, req, []agent.Step{step})}, nil
}

func (r *filterReconciler) Apply(ctx context.Context, obj *store.Object[FilterSpec, ScriptStatus], plan reconcile.Plan, ex reconcile.Executor) (ScriptStatus, error) {
	return r.m.applyScript(ctx, obj.Generation, plan, ex, obj.Status)
}

func (m *Module) applyScript(ctx context.Context, generation int64, plan reconcile.Plan, ex reconcile.Executor, st ScriptStatus) (ScriptStatus, error) {
	if _, err := run(ctx, generation, plan, ex, &st.Status); err != nil {
		return st, err
	}
	for _, s := range plan.Steps {
		if s.Op != SyncSieve.Name() {
			continue
		}
		raw, _ := json.Marshal(s.Input)
		var in SyncSieveInput
		if json.Unmarshal(raw, &in) == nil {
			for _, sc := range in.Scripts {
				if sc.Name == render.SieveMain {
					st.Script = sc.Content
				}
			}
		}
	}
	return st, nil
}

// sieveStep renders a mailbox's scripts from its filters, its automatic
// reply and the spam settings, and keeps them through ManageSieve. remove
// names a filter's own script to take away.
func (m *Module) sieveStep(ctx context.Context, rd store.Reader, mb *store.Object[MailboxSpec, MailboxStatus], remove string) (agent.Step, error) {
	in := render.SieveInput{Address: mb.Spec.Address}
	srv, err := serverOf(ctx, rd)
	if err != nil {
		return agent.Step{}, err
	}
	spec := ServerSpec{}
	if srv != nil {
		spec = srv.Spec
	}
	spam := effectiveSpam(spec.Spam)
	in.Spam = mb.Spec.Spam.Filter != "off"
	junk := spam.JunkScore
	if mb.Spec.Spam.JunkScore > 0 {
		junk = mb.Spec.Spam.JunkScore
	}
	in.JunkStars = int(junk)
	d, err := domainOf(ctx, rd, mb.Scope, mb.Spec.Address)
	if err != nil {
		return agent.Step{}, err
	}
	in.Allow = append(in.Allow, mb.Spec.Spam.AllowList...)
	in.Block = append(in.Block, mb.Spec.Spam.BlockList...)
	if d != nil {
		in.Allow = append(in.Allow, d.Spec.Spam.AllowList...)
		in.Block = append(in.Block, d.Spec.Spam.BlockList...)
	}
	scope := mb.Scope
	responders, _, err := Autoresponder.List(ctx, rd, store.Query{Scope: &scope, Index: map[string]string{"mailbox": string(mb.ID)}, Limit: 2})
	if err != nil {
		return agent.Step{}, err
	}
	for _, a := range responders {
		if a.Deleted() || a.Spec.Mode == "off" {
			continue
		}
		in.Vacation = &render.Vacation{
			Subject: a.Spec.Subject, Body: a.Spec.Body, Starts: a.Spec.Starts, Ends: a.Spec.Ends,
			Days: a.Spec.IntervalDays, Addresses: []string{mb.Spec.Address},
		}
	}
	filters, _, err := Filter.List(ctx, rd, store.Query{Scope: &scope, Index: map[string]string{"mailbox": string(mb.ID)}, Limit: store.MaxLimit})
	if err != nil {
		return agent.Step{}, err
	}
	slices.SortStableFunc(filters, func(a, b *store.Object[FilterSpec, ScriptStatus]) int {
		if a.Spec.Order != b.Spec.Order {
			return a.Spec.Order - b.Spec.Order
		}
		return strings.Compare(string(a.ID), string(b.ID))
	})
	sync := SyncSieveInput{Address: mb.Spec.Address, Active: render.SieveMain}
	for _, f := range filters {
		if f.Deleted() || f.Spec.Disabled {
			continue
		}
		sf := render.SieveFilter{ID: string(f.ID), Name: f.Spec.Name, Script: f.Spec.Script}
		for _, r := range f.Spec.Rules {
			sf.Rules = append(sf.Rules, render.SieveRule{Field: r.Field, Header: r.Header, Match: r.Match, Value: r.Value, Action: r.Action, Target: r.Target, Stop: r.Stop})
		}
		in.Filters = append(in.Filters, sf)
		if strings.TrimSpace(f.Spec.Script) != "" {
			sync.Scripts = append(sync.Scripts, mailauth.ScriptRequest{Name: render.SieveFilterScript(string(f.ID)), Content: f.Spec.Script})
		}
	}
	sync.Scripts = append([]mailauth.ScriptRequest{{Name: render.SieveMain, Content: render.SieveScript(in)}}, sync.Scripts...)
	if remove != "" {
		sync.Remove = []string{remove}
	}
	return SyncSieve.Titled("Keep "+mb.Spec.Address+"'s filters", sync), nil
}

// App passwords.

type appPasswordReconciler struct{ m *Module }

// appPasswordsOf lists a mailbox's app passwords.
func appPasswordsOf(ctx context.Context, rd store.Reader, mailbox store.ID) ([]*store.Object[AppPasswordSpec, AppPasswordStatus], error) {
	list, _, err := AppPassword.List(ctx, rd, store.Query{Index: map[string]string{"mailbox": string(mailbox)}, Limit: store.MaxLimit})
	var out []*store.Object[AppPasswordSpec, AppPasswordStatus]
	for _, a := range list {
		if !a.Deleted() {
			out = append(out, a)
		}
	}
	return out, err
}

// appPasswordFile is the step that writes an app password for the mail
// service.
func (m *Module) appPasswordFile(ctx context.Context, r secrets.Reader, address string, a *store.Object[AppPasswordSpec, AppPasswordStatus]) (agent.Step, error) {
	hash, err := m.hashPassword(ctx, r, a.Spec.Password)
	if err != nil {
		return agent.Step{}, err
	}
	fp := ""
	if a.Spec.Password != "" {
		v, err := r.Get(ctx, secrets.Ref(a.Spec.Password))
		if err != nil {
			return agent.Step{}, err
		}
		key, err := m.secret(ctx, r, secretFingerprint)
		if err != nil {
			return agent.Step{}, err
		}
		fp = mailauth.Fingerprint(key, string(v))
	}
	data, _ := json.MarshalIndent(mailauth.AppPassword{ID: string(a.ID), Name: a.Spec.Name, Hash: hash, Fingerprint: fp, Services: a.Spec.Services, Expires: a.Spec.Expires}, "", "  ")
	return writeConfig("Give "+address+" the app password "+a.Spec.Name, []ConfigFile{file(mailauth.AppPasswordFile(dbDir, address, string(a.ID)), data, 0o640, ownerDB)}, nil, nil), nil
}

func (r *appPasswordReconciler) Plan(ctx context.Context, obj *store.Object[AppPasswordSpec, AppPasswordStatus], req reconcile.Request) (reconcile.Plan, error) {
	mb, err := mailboxFor(ctx, req.Read, obj.Spec.Mailbox)
	if err != nil {
		return reconcile.Plan{}, nil
	}
	path := mailauth.AppPasswordFile(dbDir, mb.Spec.Address, string(obj.ID))
	if obj.Deleted() || mb.Deleted() {
		return reconcile.Plan{Steps: r.m.whenInstalled(ctx, req, []agent.Step{
			agent.RemovePath.Titled("Remove the app password "+obj.Spec.Name, agent.RemovePathInput{Path: path}),
		})}, nil
	}
	step, err := r.m.appPasswordFile(ctx, req.Secrets, mb.Spec.Address, obj)
	if err != nil {
		return reconcile.Plan{}, err
	}
	return reconcile.Plan{Steps: []agent.Step{
		dir(mailboxDir(mb.Spec.Address), 0o750, ownerDB),
		step,
		MailboxUsage.Titled("Read the mail service's counters", UsageInput{}),
	}}, nil
}

func (r *appPasswordReconciler) Apply(ctx context.Context, obj *store.Object[AppPasswordSpec, AppPasswordStatus], plan reconcile.Plan, ex reconcile.Executor) (AppPasswordStatus, error) {
	st := obj.Status
	results, err := run(ctx, obj.Generation, plan, ex, &st.Status)
	if err != nil {
		return st, err
	}
	if usage, ok := outputOf[Usage](results, MailboxUsage.Name()); ok {
		for who, t := range usage.Stats.Logins {
			if strings.HasSuffix(who, "#"+string(obj.ID)) {
				st.LastUsed = t
			}
		}
	}
	return st, nil
}

// whenInstalled keeps steps that remove a resource's part of the mail
// server from failing on a server where the module's software was never
// installed, or was removed first: there is nothing to remove then.
func (m *Module) whenInstalled(ctx context.Context, req reconcile.Request, steps []agent.Step) []agent.Step {
	if !req.Resource.Deleted() {
		return steps
	}
	return []agent.Step{OnlyInstalled.Titled("Remove what the mail server kept", OnlyInstalledInput{Steps: steps})}
}
