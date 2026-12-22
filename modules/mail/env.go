package mail

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// Where the mail service's data directory and its parts are.
const (
	dbDir       = mailauth.DataDir
	privateDir  = render.Generated + "/private"
	webmailConf = render.Generated + "/webmail"
	// platformUser is how the panel signs in to send its own mail.
	platformUser = "racksail-platform"
	// certName is the certificate the edge keeps for the mail hostname.
	certName = "mail"
)

// Owners of what the plans write.
var (
	ownerDB      = system.Owner{Group: mailauth.ServiceUser}
	ownerService = system.Owner{User: mailauth.ServiceUser, Group: mailauth.ServiceUser}
	ownerRspamd  = system.Owner{Group: rspamdUser}
	ownerWebmail = system.Owner{Group: render.WebmailUser}
)

// plan is what every plan of the module works out from the store and the
// machine: the server's settings and name, the certificate, the outgoing
// addresses, and the secrets.
type planEnv struct {
	m        *Module
	ctx      context.Context
	rd       store.Reader
	secrets  secrets.Reader
	facts    system.MachineFacts
	server   *store.Object[ServerSpec, ServerStatus]
	spec     ServerSpec
	hostname string
	effects  []system.Effect
	// choosesCertificate says the plan is the mail server's, which
	// chooses the certificate every plan's configuration names.
	choosesCertificate bool
}

// newPlan reads what the module's plans share.
func (m *Module) newPlan(ctx context.Context, req reconcile.Request) (*planEnv, error) {
	p := &planEnv{m: m, ctx: ctx, rd: req.Read, secrets: req.Secrets, facts: req.Facts}
	if p.secrets == nil {
		if svc := m.services(); svc != nil {
			p.secrets = svc.Secrets
		}
	}
	srv, err := serverOf(ctx, req.Read)
	if err != nil {
		return nil, err
	}
	p.server = srv
	if srv != nil {
		p.spec = srv.Spec
	}
	p.spec = effectiveServer(p.spec)
	p.hostname = hostnameOf(p.spec, req.Facts)
	return p, nil
}

// effectiveServer fills in what a server's settings leave out.
func effectiveServer(s ServerSpec) ServerSpec {
	obj := &store.Object[ServerSpec, ServerStatus]{Spec: s}
	_ = defaultServer(context.Background(), obj)
	return obj.Spec
}

// hostnameOf is the mail hostname: the server's setting, or the machine's
// own name. Every configuration names it, so a machine's name that isn't
// a domain name is left out.
func hostnameOf(s ServerSpec, facts system.MachineFacts) string {
	if s.Hostname != "" {
		return s.Hostname
	}
	fqdn, host := strings.ToLower(facts.FQDN), strings.ToLower(facts.Hostname)
	for _, name := range []string{fqdn, host} {
		if strings.Contains(name, ".") && mailauth.ValidDomain(name) {
			return name
		}
	}
	if host != "" && mailauth.ValidDomain(host+".localdomain") {
		return host + ".localdomain"
	}
	return "localhost.localdomain"
}

// serverOf reads the mail server's settings, nil when there are none yet.
func serverOf(ctx context.Context, rd store.Reader) (*store.Object[ServerSpec, ServerStatus], error) {
	list, _, err := Server.List(ctx, rd, store.Query{Limit: 2})
	if err != nil {
		return nil, err
	}
	for _, s := range list {
		if !s.Deleted() {
			return s, nil
		}
	}
	return nil, nil
}

// exists reports whether resources of a kind exist that aren't being
// deleted.
func exists(ctx context.Context, rd store.Reader, kind string) (bool, error) {
	page, err := rd.List(ctx, store.Query{Kind: kind, Limit: 5})
	if err != nil {
		return false, err
	}
	for _, r := range page.Items {
		if !r.Deleted() {
			return true, nil
		}
	}
	return false, nil
}

// secret reads one of the module's secrets.
func (p *planEnv) secret(name string) (string, error) { return p.m.secret(p.ctx, p.secrets, name) }

// platformFrom is the address the panel's mail comes from.
func (p *planEnv) platformFrom() string {
	if p.spec.PlatformSender != "" {
		return p.spec.PlatformSender
	}
	return "racksail@" + p.hostname
}

// reportsAddress is where DMARC and TLS reports are sent.
func (p *planEnv) reportsAddress() string { return "reports@" + p.hostname }

// certificate is the certificate Postfix and Cyrus present, which every
// plan's configuration names. The mail server's plan chooses it; the other
// plans keep to the one the server chose last, as its status says, so a
// certificate installed in between reaches the configuration through the
// server, which is reconciled for it at once, and never through a domain's
// or a mailbox's resync, which would take the change for drift.
func (p *planEnv) certificate() ServerCertificate {
	if !p.choosesCertificate && p.server != nil && p.server.Status.Certificate.Chain != "" {
		return p.server.Status.Certificate
	}
	return p.chooseCertificate()
}

// chooseCertificate is the certificate the mail server chooses: the
// edge's, once it has one installed for the mail hostname, or the
// self-signed one the server makes until then.
func (p *planEnv) chooseCertificate() ServerCertificate {
	svc := p.m.services()
	if svc != nil && p.server != nil {
		if certs, err := capabilities.Certificates.Get(svc.Capabilities); err == nil {
			list, err := certs.Certificates(p.ctx, p.rd, p.server.ID)
			if err == nil {
				for _, c := range list {
					if c.Name == certName && !c.NotAfter.IsZero() {
						return ServerCertificate{Chain: c.Chain, Key: c.Key, Trusted: true, NotAfter: c.NotAfter, Error: c.Error}
					}
					if c.Name == certName && c.Error != "" {
						return ServerCertificate{Chain: render.OwnChain, Key: render.OwnKey, Error: c.Error}
					}
				}
			}
		}
	}
	return ServerCertificate{Chain: render.OwnChain, Key: render.OwnKey}
}

// transportName names the Postfix transport of an outgoing address.
func transportName(ip string) string {
	return "smtp-" + strings.NewReplacer(".", "-", ":", "-").Replace(ip)
}

// mailAddresses are the server's addresses for outgoing mail, as the
// network module keeps them: the server's own, and those dedicated to an
// account. Without the network's addresses there are none, and mail leaves
// from the default route's address.
func (m *Module) mailAddresses(ctx context.Context, rd store.Reader) []capabilities.NetworkAddress {
	svc := m.services()
	if svc == nil {
		return nil
	}
	addrs, err := capabilities.Addresses.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	list, err := addrs.Addresses(ctx, rd, capabilities.AddressFilter{Role: capabilities.AddressMail})
	if err != nil {
		return nil
	}
	slices.SortStableFunc(list, func(a, b capabilities.NetworkAddress) int {
		switch {
		case a.IP.Is4() && !b.IP.Is4():
			return -1
		case !a.IP.Is4() && b.IP.Is4():
			return 1
		}
		return a.IP.Compare(b.IP)
	})
	return list
}

// ownAddresses are the server's addresses as the network module keeps
// them, with the public ones NAT maps them to, which port 25 refuses.
func (m *Module) ownAddresses(ctx context.Context, rd store.Reader) []string {
	svc := m.services()
	if svc == nil {
		return nil
	}
	addrs, err := capabilities.Addresses.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	list, err := addrs.Addresses(ctx, rd, capabilities.AddressFilter{})
	if err != nil {
		return nil
	}
	var out []string
	for _, a := range list {
		for _, ip := range []netip.Addr{a.IP, a.Public} {
			if ip.IsValid() {
				out = append(out, ip.String())
			}
		}
	}
	return out
}

// ownOutbound is the address a domain's mail leaves from when it has one
// of its own: the address its settings name, or else its account's own
// address for outgoing mail. named says the settings name an address mail
// may leave from, or one that isn't for outgoing mail at all, which the
// domain's reconcile refuses. An address dedicated to another account's
// mail is that account's alone: a domain that names one, as when the
// address went to that account after the domain named it, leaves from its
// account's own address or the server's instead.
func ownOutbound(addrs []capabilities.NetworkAddress, spec DomainSpec, scope store.Scope) (a capabilities.NetworkAddress, ok, named bool) {
	if spec.OutboundAddress != "" {
		want, err := netip.ParseAddr(spec.OutboundAddress)
		if err != nil {
			return a, false, true
		}
		i := slices.IndexFunc(addrs, func(x capabilities.NetworkAddress) bool { return x.IP.Unmap() == want.Unmap() })
		switch {
		case i < 0:
			return a, false, true
		case mayLeaveFrom(addrs[i], scope):
			return addrs[i], true, true
		}
	}
	if scope.Level == store.ScopeAccount {
		for _, x := range addrs {
			if x.Owner == scope.ID {
				return x, true, false
			}
		}
	}
	return a, false, false
}

// namedElsewhere reports whether the address a domain's settings name for
// its outgoing mail is another account's, so its mail leaves from another.
func namedElsewhere(addrs []capabilities.NetworkAddress, spec DomainSpec, scope store.Scope) bool {
	want, err := netip.ParseAddr(spec.OutboundAddress)
	if err != nil {
		return false
	}
	i := slices.IndexFunc(addrs, func(x capabilities.NetworkAddress) bool { return x.IP.Unmap() == want.Unmap() })
	return i >= 0 && !mayLeaveFrom(addrs[i], scope)
}

// mayLeaveFrom reports whether mail of a scope's domains may leave from an
// address for outgoing mail: the server's own, or one dedicated to the
// scope's account.
func mayLeaveFrom(a capabilities.NetworkAddress, scope store.Scope) bool {
	return a.Owner == "" || scope.Level == store.ScopeAccount && a.Owner == scope.ID
}

// greetsAs is the name mail that leaves from an address greets other
// servers with: the address's reverse name, or else the mail hostname.
func greetsAs(a capabilities.NetworkAddress, hostname string) string {
	if name := strings.ToLower(strings.TrimSuffix(a.ReverseName, ".")); name != "" {
		return name
	}
	return hostname
}

// serverOutbound is the server's own address for outgoing mail, which
// mail without an address of its own leaves from.
func serverOutbound(addrs []capabilities.NetworkAddress) (capabilities.NetworkAddress, bool) {
	for _, x := range addrs {
		if x.Owner == "" {
			return x, true
		}
	}
	return capabilities.NetworkAddress{}, false
}

// outboundOf is the address a domain's mail leaves from: its own, or the
// server's for outgoing mail; ok is false when mail leaves from the
// default route's address.
func outboundOf(addrs []capabilities.NetworkAddress, spec DomainSpec, scope store.Scope) (capabilities.NetworkAddress, bool) {
	if a, ok, named := ownOutbound(addrs, spec, scope); ok || named {
		return a, ok
	}
	return serverOutbound(addrs)
}

// transports are the server's addresses for outgoing mail, each a Postfix
// transport some domains' mail leaves by.
func (p *planEnv) transports() []render.Transport {
	var out []render.Transport
	for _, a := range p.m.mailAddresses(p.ctx, p.rd) {
		out = append(out, render.Transport{Name: transportName(a.IP.String()), Address: a.IP.String(), HELO: greetsAs(a, p.hostname)})
	}
	slices.SortFunc(out, func(a, b render.Transport) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// renderServer is the server-wide configuration's input.
func (p *planEnv) renderServer() render.Server {
	cert := p.certificate()
	s := render.Server{
		Hostname: p.hostname, MessageSizeBytes: int64(p.spec.MessageSizeMB) << 20,
		Chain: cert.Chain, Key: cert.Key, Transports: p.transports(),
		POP3: p.spec.Protocols.POP3, JMAP: p.spec.Protocols.JMAP,
		Spam: render.Spam{
			JunkScore: p.spec.Spam.JunkScore, QuarantineScore: p.spec.Spam.QuarantineScore, RejectScore: p.spec.Spam.RejectScore,
			Greylisting: p.spec.Spam.Greylisting, AllowList: p.spec.Spam.AllowList, BlockList: p.spec.Spam.BlockList,
		},
		LocalPerHour: p.spec.Limits.LocalPerHour, RecipientsPerMessage: p.spec.Limits.RecipientsPerMessage,
		Valkey: render.ValkeySocket, OwnAddresses: p.m.ownAddresses(p.ctx, p.rd),
	}
	if r := p.spec.Relay; r.Host != "" {
		port := r.Port
		if port == 0 {
			port = 587
		}
		s.Relay = &render.Relay{Host: r.Host, Port: port}
	}
	return s
}

// patch offers a configuration document to the system hooks of its
// point, keeping their contributions in the plan's effects.
func (p *planEnv) patch(service, part, target string, doc render.Patched) (render.Patched, error) {
	svc := p.m.services()
	if svc == nil || svc.Hooks == nil {
		return doc, nil
	}
	res, err := svc.Hooks.PatchConfig(p.ctx, service, part, doc)
	if err != nil {
		return nil, err
	}
	p.effects = append(p.effects, res.Effects(target)...)
	return res.Config, nil
}

// file is a configuration file.
func file(path string, content []byte, mode agent.Mode, owner system.Owner) ConfigFile {
	return ConfigFile{Path: path, Content: content, Mode: mode, Owner: owner}
}

// dir is a step that makes a directory.
func dir(path string, mode agent.Mode, owner system.Owner) agent.Step {
	return agent.EnsureDir.Titled("Make "+path, agent.EnsureDirInput{Path: path, Mode: mode, Owner: owner, Parents: true})
}

// writeConfig is a step that writes configuration and reloads or restarts
// what reads it.
func writeConfig(title string, files []ConfigFile, reload, restart []string) agent.Step {
	return WriteConfig.Titled(title, WriteConfigInput{Files: files, Reload: reload, Restart: restart})
}

// parts say which of the mail server's software a plan needs in place.
type parts struct {
	postfix bool
	rspamd  bool
	cyrus   bool
}

// install returns the steps that install a piece of upstream software:
// the packages named, or all of it.
func (p *planEnv) install(upstream string, packages ...string) ([]agent.Step, error) {
	return modules.InstallSteps(p.ctx, p.rd, p.m.Manifest(), upstream, modules.Install{Packages: packages})
}

// cyrusPackages are the packages of Cyrus the server's settings need.
// Debian ships its POP3 server and the HTTP server that answers JMAP apart
// from the rest, and Cyrus stops altogether over a service whose program
// isn't there.
func (p *planEnv) cyrusPackages() []string {
	packages := []string{"cyrus-imapd"}
	if p.spec.Protocols.POP3 {
		packages = append(packages, "cyrus-pop3d")
	}
	if p.spec.Protocols.JMAP {
		packages = append(packages, "cyrus-caldav")
	}
	return packages
}

// serverJSON is what the mail service needs of the whole server.
func (p *planEnv) serverJSON() ([]byte, error) {
	srs, err := p.secret(secretSRS)
	if err != nil {
		return nil, err
	}
	token, err := p.secret(secretToken)
	if err != nil {
		return nil, err
	}
	fp, err := p.secret(secretFingerprint)
	if err != nil {
		return nil, err
	}
	admin, err := p.secret(secretAdmin)
	if err != nil {
		return nil, err
	}
	platform, err := p.secret(secretPlatform)
	if err != nil {
		return nil, err
	}
	sieve, err := p.secret(secretSieve)
	if err != nil {
		return nil, err
	}
	jmap, err := p.secret(secretJMAP)
	if err != nil {
		return nil, err
	}
	s := mailauth.Server{
		Hostname: p.hostname, SRSDomain: p.hostname, SRSSecrets: []string{srs}, TokenKeys: []string{token},
		FingerprintKey: fp,
		AdminHash:      mailauth.HashPassword(admin, derivedSalt(fp, "admin", admin)),
		Platform: mailauth.PlatformSender{
			Username: platformUser, Hash: mailauth.HashPassword(platform, derivedSalt(fp, "platform", platform)),
			From: []string{p.platformFrom()},
		},
		Cyrus: mailauth.CyrusSenders{
			Sieve: mailauth.Login{Username: mailauth.SieveSender, Hash: mailauth.HashPassword(sieve, derivedSalt(fp, "sieve", sieve))},
			JMAP:  mailauth.Login{Username: mailauth.JMAPSender, Hash: mailauth.HashPassword(jmap, derivedSalt(fp, "jmap", jmap))},
		},
		ReportsAddress: p.reportsAddress(), Postmaster: p.spec.Postmaster,
		Limits: mailauth.Limits{
			MailboxPerHour: p.spec.Limits.MailboxPerHour, AccountPerHour: p.spec.Limits.AccountPerHour,
			RecipientsPerMessage: p.spec.Limits.RecipientsPerMessage,
		},
	}
	if r := p.spec.Relay; r.Host != "" {
		relay, err := p.relay(r)
		if err != nil {
			return nil, err
		}
		s.Relay = relay
	}
	if a, ok := serverOutbound(p.m.mailAddresses(p.ctx, p.rd)); ok {
		s.Transport = transportName(a.IP.String()) + ":"
	}
	return json.MarshalIndent(s, "", "  ")
}

// relay resolves a relay's password.
func (p *planEnv) relay(r RelaySettings) (*mailauth.Relay, error) {
	if r.Host == "" {
		return nil, nil
	}
	port := r.Port
	if port == 0 {
		port = 587
	}
	out := &mailauth.Relay{Host: r.Host, Port: port, Username: r.Username}
	if r.Password != "" {
		v, err := p.secrets.Get(p.ctx, secrets.Ref(r.Password))
		if err != nil {
			return nil, err
		}
		out.Password = string(v)
	}
	return out, nil
}

// baseSteps are the steps that put the mail server in place for what a
// resource needs: the software, the mail service, and the configuration
// of Postfix, Rspamd and Cyrus. Every step does nothing once things are
// as they should be, so each plan can carry them.
func (p *planEnv) baseSteps(need parts) ([]agent.Step, error) {
	var steps []agent.Step
	add := func(upstream ...string) error {
		for _, u := range upstream {
			s, err := p.install(u)
			if err != nil {
				return err
			}
			steps = append(steps, s...)
		}
		return nil
	}
	if need.postfix || need.rspamd {
		if err := add("postfix", "rspamd"); err != nil {
			return nil, err
		}
		valkey, err := p.install("valkey")
		if err != nil {
			return nil, err
		}
		steps = append(steps, quietly(valkey, "valkey-server.service")...)
	}
	if need.cyrus {
		cyrus, err := p.install("cyrus-imapd", p.cyrusPackages()...)
		if err != nil {
			return nil, err
		}
		steps = append(steps, cyrus...)
	}
	steps = append(steps,
		agent.EnsureUser.Titled("Add the mail service's user", agent.EnsureUserInput{
			Name: mailauth.ServiceUser, System: true, Home: "/nonexistent", Locked: true, Comment: "Racksail mail service",
		}),
		dir(render.Generated, 0o755, system.Owner{}),
		dir(dbDir, 0o750, ownerDB),
		dir(dbDir+"/domains", 0o750, ownerDB),
		dir(dbDir+"/users", 0o750, ownerDB),
		dir(dbDir+"/aliases", 0o750, ownerDB),
		dir(dbDir+"/accounts", 0o750, ownerDB),
		dir(privateDir, 0o750, ownerDB),
		dir(mailauth.StateDir, 0o750, ownerService),
		dir(mailauth.ReportsDir, 0o750, ownerService),
	)
	srv, err := p.serverJSON()
	if err != nil {
		return nil, err
	}
	admin, err := p.secret(secretAdmin)
	if err != nil {
		return nil, err
	}
	steps = append(steps, writeConfig("Write the mail service's settings", []ConfigFile{
		file(mailauth.ServerFile(dbDir), srv, 0o640, ownerDB),
		file(mailauth.AdminSecretFile, []byte(admin+"\n"), 0o640, ownerDB),
	}, nil, nil))
	steps = append(steps,
		EnsureUnits.Titled("Install the mail service", EnsureUnitsInput{Set: UnitsAuth}),
		agent.EnableUnits.Titled("Start the mail service at boot", agent.UnitsInput{Names: render.AuthUnitNames(need.cyrus)}),
		StartService.Titled("Start the mail service", NoInput{}),
		EnsureOwnCertificate.Titled("Make the mail server's own certificate", OwnCertificateInput{Hostname: p.hostname}),
	)

	in := p.renderServer()
	if need.postfix || need.rspamd {
		mainDoc, err := p.patch("postfix", "main", render.PostfixDir+"/main.cf", render.MainDoc(in))
		if err != nil {
			return nil, err
		}
		masterDoc, err := p.patch("postfix", "master", render.PostfixDir+"/master.cf", render.MasterDoc(in))
		if err != nil {
			return nil, err
		}
		steps = append(steps, ConfigurePostfix.Titled("Configure Postfix", postfixInput(mainDoc, masterDoc, in.OwnAddresses)))

		valkeySteps, password, err := p.valkeySteps()
		if err != nil {
			return nil, err
		}
		steps = append(steps, valkeySteps...)
		rspamdDoc, err := p.patch("rspamd", "config", render.RspamdLocal, render.RspamdDoc(in))
		if err != nil {
			return nil, err
		}
		var files []ConfigFile
		written := render.WriteRspamd(render.WithValkeyPassword(rspamdDoc, password))
		for _, name := range sortedNames(written) {
			if name == render.RspamdSecretFile {
				files = append(files, file(render.RspamdLocal+"/"+name, written[name], 0o640, ownerRspamd))
				continue
			}
			files = append(files, file(render.RspamdLocal+"/"+name, written[name], 0o644, system.Owner{}))
		}
		files = append(files, file(render.RspamdLocalLua, render.RspamdLua(render.LuaInput{
			Hostname: p.hostname, Platform: platformUser, PanelAddresses: []string{p.platformFrom(), p.reportsAddress()},
		}), 0o644, system.Owner{}))
		uids, err := p.accountUIDs()
		if err != nil {
			return nil, err
		}
		files = append(files, file(render.AccountUIDs, uids, 0o644, system.Owner{}))
		maps := render.SenderMaps(in.Spam.AllowList, in.Spam.BlockList)
		for _, name := range sortedNames(maps) {
			files = append(files, file(name, maps[name], 0o644, system.Owner{}))
		}
		steps = append(steps,
			dir(render.SpoolDir, 0o755, system.Owner{}),
			dir(render.MilterDir, 0o750, system.Owner{User: rspamdUser, Group: "postfix"}),
			dir(render.RspamdLocal, 0o755, system.Owner{}),
			dir(render.RspamdMapDir, 0o755, system.Owner{}),
			dir(render.DomainOwnersDir, 0o755, system.Owner{}),
			dir(render.DKIMDir, 0o750, ownerRspamd),
			dir(render.DKIMSelectorsDir, 0o750, ownerRspamd),
			AssembleMap.Titled("Assemble the DKIM selectors", AssembleMapInput{Dir: render.DKIMSelectorsDir, Out: render.DKIMSelectors}),
			AssembleMap.Titled("Assemble the domains' accounts", AssembleMapInput{Dir: render.DomainOwnersDir, Out: render.DomainOwners}),
			writeConfig("Configure Rspamd", files, []string{"rspamd.service"}, nil),
		)
	}
	if need.cyrus {
		imapd, err := p.patch("cyrus", "config", render.IMAPDConf, render.IMAPDDoc(in))
		if err != nil {
			return nil, err
		}
		cyrusDoc, err := p.patch("cyrus", "services", render.CyrusConf, render.CyrusDoc(in))
		if err != nil {
			return nil, err
		}
		sieve, err := p.secret(secretSieve)
		if err != nil {
			return nil, err
		}
		jmap, err := p.secret(secretJMAP)
		if err != nil {
			return nil, err
		}
		configure := cyrusInput(imapd, cyrusDoc, sieve, jmap)
		configure.CertificateUntil = p.certificate().NotAfter
		steps = append(steps,
			dir(render.SpoolDir, 0o755, system.Owner{}),
			dir(render.LMTPDir, 0o750, system.Owner{User: render.CyrusUser, Group: "postfix"}),
			ConfigureCyrus.Titled("Configure Cyrus IMAP", configure),
		)
	}
	var units []string
	if need.postfix || need.rspamd {
		units = append(units, render.ValkeyService, "rspamd.service", "postfix.service")
	}
	if need.cyrus {
		units = append(units, "cyrus-imapd.service")
	}
	if len(units) > 0 {
		steps = append(steps, agent.EnableUnits.Titled("Start mail at boot", agent.UnitsInput{Names: units}))
		for _, u := range units {
			steps = append(steps, agent.StartUnit.Titled("Start "+strings.TrimSuffix(u, ".service"), agent.UnitInput{Name: u}))
		}
	}
	return steps, nil
}

// accountUIDs is Rspamd's map of every account's Linux user ID to the
// account, whether or not it has mail domains: sites of any account send
// through the local mail command.
func (p *planEnv) accountUIDs() ([]byte, error) {
	var b strings.Builder
	b.WriteString("# Racksail's accounts by Linux user ID, which the mail module keeps.\n")
	q := store.Query{Kind: accountKind, Limit: store.MaxLimit}
	for {
		page, err := p.rd.List(p.ctx, q)
		if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			if r.Deleted() {
				continue
			}
			var spec struct {
				Slug string `json:"slug"`
			}
			var status struct {
				UID int `json:"uid"`
			}
			_ = json.Unmarshal(r.Spec, &spec)
			_ = json.Unmarshal(r.Status, &status)
			if status.UID > 0 {
				b.Write(render.MapEntry(fmt.Sprint(status.UID), ownerName(mailauth.Account{ID: string(r.ID), Slug: spec.Slug})))
			}
		}
		if page.Next == "" {
			return []byte(b.String()), nil
		}
		q.Cursor = page.Next
	}
}

// valkeySteps put Rspamd's own Valkey in place, and return the password
// Rspamd signs in to it with.
func (p *planEnv) valkeySteps() ([]agent.Step, string, error) {
	password, err := p.secret(secretValkey)
	if err != nil {
		return nil, "", err
	}
	conf, err := render.ValkeyConf(render.Valkey{Password: password})
	if err != nil {
		return nil, "", err
	}
	unit, err := render.ValkeyUnit()
	if err != nil {
		return nil, "", err
	}
	owner := system.Owner{User: render.ValkeyUser, Group: render.ValkeyUser}
	return []agent.Step{
		agent.EnsureUser.Titled("Add the user Rspamd's Valkey runs as", agent.EnsureUserInput{
			Name: render.ValkeyUser, System: true, Home: "/nonexistent", Locked: true, Comment: "Racksail Valkey for Rspamd",
		}),
		dir(render.ValkeyState, 0o750, owner),
		writeConfig("Configure Rspamd's Valkey", []ConfigFile{file(render.ValkeyConfig, conf, 0o640, system.Owner{Group: render.ValkeyUser})},
			nil, []string{render.ValkeyService}),
		agent.EnsureUnit.Titled("Install Rspamd's Valkey", agent.EnsureUnitInput{Name: render.ValkeyService, Content: unit}),
	}, password, nil
}

// baseChecks confirm the mail server's services run.
func baseChecks(need parts) []reconcile.HealthCheck {
	checks := []reconcile.HealthCheck{{Name: "the mail service", Type: "unit", Target: render.AuthService}}
	if need.postfix || need.rspamd {
		checks = append(checks,
			reconcile.HealthCheck{Name: "Postfix", Type: "unit", Target: "postfix.service"},
			reconcile.HealthCheck{Name: "Rspamd", Type: "unit", Target: "rspamd.service"},
			reconcile.HealthCheck{Name: "Rspamd's Valkey", Type: "unit", Target: render.ValkeyService})
	}
	if need.cyrus {
		checks = append(checks, reconcile.HealthCheck{Name: "Cyrus IMAP", Type: "unit", Target: "cyrus-imapd.service"})
	}
	return checks
}

func sortedNames[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// declareConfigs declares the configuration points the module offers, with
// the service's own checks.
func declareConfigs(reg *hooks.Registry) error {
	for _, c := range []hooks.ConfigService{
		{Point: "system.postfix.main", Description: "Patches to Postfix's main.cf: a setting's name and its value.", Check: wrapCheck(render.CheckMain),
			Invariants: []hooks.Invariant{
				hooks.KeepValue("smtpd_sender_login_maps", "who may send as which address"),
				hooks.KeepValue("smtpd_relay_restrictions", "who may relay mail through the server"),
				hooks.KeepValue("smtpd_tls_auth_only", "that passwords are only sent over TLS"),
				hooks.KeepValue("smtpd_milters", "that Rspamd checks what is sent as which domain"),
				hooks.KeepValue("non_smtpd_milters", "that Rspamd checks what sites send as which domain"),
				hooks.KeepValue("smtpd_client_restrictions", "that port 25 refuses the server's own addresses"),
				hooks.KeepValue("smtpd_end_of_data_restrictions", "the sending limits of mailboxes and accounts"),
			}},
		{Point: "system.postfix.master", Description: "Patches to Postfix's master.cf services, by name/type.", Check: wrapCheck(render.CheckMaster)},
		{Point: "system.cyrus.config", Description: "Patches to Cyrus IMAP's imapd.conf.", Check: wrapCheck(render.CheckIMAPD),
			Invariants: []hooks.Invariant{
				hooks.KeepValue("admins", "who administers every mailbox"),
				hooks.KeepValue("allowplaintext", "that passwords are only sent over TLS"),
				hooks.KeepValue("sasl_saslauthd_path", "where passwords are checked"),
			}},
		{Point: "system.cyrus.services", Description: "Patches to Cyrus IMAP's cyrus.conf: the services and events of its master.", Check: wrapCheck(render.CheckCyrus)},
		{Point: "system.rspamd.config", Description: "Patches to Rspamd's local settings, by local.d file.", Check: wrapCheck(render.CheckRspamd)},
	} {
		if err := reg.DeclareConfig(c); err != nil {
			return err
		}
	}
	return nil
}

func wrapCheck(f func(render.Patched) error) func(context.Context, map[string]any) error {
	return func(_ context.Context, doc map[string]any) error { return f(doc) }
}

// mailboxDir is a mailbox's directory in the data directory.
func mailboxDir(address string) string { return path.Dir(mailauth.MailboxFile(dbDir, address)) }
