package ai

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// reach is what a change does with an address or host its input names.
type reach int

const (
	// reachAsks: setting the field routes mail to an address the call
	// names, has the server send data to, fetch from or connect to an
	// address or host it names, runs a command it names, lets in a key, a
	// person or an address it names or changes who may reach the server or
	// what it serves, rewords what the panel emails customers, changes the
	// rules or settings other changes follow, or accepts for the person
	// what the panel asks them to accept, such as a license; or the call
	// answers with a key, a token or a link that lets whoever reads it in.
	// Such a call waits for the person's approval whatever the
	// conversation's mode, as a prompt injection could have chosen the
	// address, the command or the key, or asked for the acceptance.
	reachAsks reach = iota + 1
	// reachDenied: the field says where the panel sends notifications,
	// customer emails or billing events, so no tool takes it.
	reachDenied
)

// reachRule is what the fields of one kind's changes reach.
type reachRule struct {
	// on is the kind, or the operation's ID for operations without one.
	on string
	// fields end the paths of the input fields the rule is about, as
	// forwardTo ends body.spec.forwardTo; without any, the rule is about
	// every change of the kind.
	fields []string
	// keepsOut says fewer values of the fields let more in, as with an
	// allow list that lets everyone in once it is empty, a deny list, or a
	// choice between the panel's people and everyone that means everyone
	// when left out: a planned change that drops one of their values asks
	// as one that adds one does.
	keepsOut bool
	reach    reach
}

// reachRules are the changes that reach addresses their input names, run
// commands it names, let in keys, people or addresses it names, change who
// may reach the server or what it serves, make what their input doesn't
// show or accept something for the person, and the actions that answer
// with a way in. Tests read every field of the whole API document and fail
// on a field that names an address, holds a command, lets someone sign in
// or says who or where from may reach something, which none of these, the
// secrets every call carries apart (secretsField) or their own lists of
// fields checked to reach, run or let in nothing account for; another does
// the same for fields that accept or approve something; another fails on
// an operation that applies, undoes, submits, imports, restores, rolls
// back or retries without being left out, asking, or checked to bring back
// nothing that reaches an address; and another on one that answers with a
// key, a token or a link without asking or being checked to let nobody in
// with it.
var reachRules = []reachRule{
	// Where the panel sends people's notifications and customers' emails.
	{on: "core.user", fields: []string{"email"}, reach: reachDenied},
	{on: "updateMe", fields: []string{"email"}, reach: reachDenied},
	{on: "hosting.customer", fields: []string{"contact"}, reach: reachDenied},
	{on: "hosting.reseller", fields: []string{"contact", "supportEmail", "supportUrl"}, reach: reachDenied},

	// Mail routed to addresses and servers a change names.
	{on: "mail.alias", reach: reachAsks},
	{on: "mail.filter", reach: reachAsks},
	{on: "mail.autoresponder", reach: reachAsks},
	{on: "mail.import", reach: reachAsks},
	{on: "mail.mailbox", fields: []string{"forwardTo"}, reach: reachAsks},
	{on: "mail.server", fields: []string{"relay", "postmaster"}, reach: reachAsks},
	{on: "mail.domain", fields: []string{"relay", "catchAll"}, reach: reachAsks},
	// The mail hostname is the host every domain's MX, SPF and client setup
	// records name, which the mail module's hooks re-point when it changes,
	// and the server's domain is the mail hostname's when it has none of
	// its own. Customers' replies to the panel's emails go to its sender.
	{on: "mail.server", fields: []string{"hostname", "platformSender"}, reach: reachAsks},
	{on: "network.settings", fields: []string{"domain"}, reach: reachAsks},

	// Email sent to an address the call names, and what customers' emails say.
	{on: "openCoreAccount", fields: []string{"owner"}, reach: reachAsks},
	{on: "migration.migration", fields: []string{"settings", "mapping.email"}, reach: reachAsks},
	{on: "hosting.email_template", reach: reachAsks},

	// Data sent to, fetched from or connected to an address a change names.
	{on: "backups.destination", reach: reachAsks},
	{on: "backups.archive", fields: []string{"recipients"}, reach: reachAsks},
	{on: "backups.key", fields: []string{"recipient"}, reach: reachAsks},
	{on: "cluster.server", fields: []string{"address"}, reach: reachAsks},
	{on: "monitoring.check", fields: []string{"target"}, reach: reachAsks},
	{on: "monitoring.settings", fields: []string{"export"}, reach: reachAsks},
	{on: "vms.iso", fields: []string{"source.url"}, reach: reachAsks},
	{on: "web.site", fields: []string{"source.archive.url", "source.git.url", "container.image"}, reach: reachAsks},
	// Environments are free-form, and their values tell code where to send
	// mail, errors or data, such as an SMTP relay, an error tracker's DSN
	// or a database's URL. Encrypted variables reach as far and override
	// the plain ones: they arrive in a change's secrets, which give the
	// field referring to them a new reference, whether the resource's own
	// update sets them or an operation sets one of them.
	{on: "web.site", fields: []string{"env", "secrets"}, reach: reachAsks},
	{on: "containers.app", fields: []string{"env", "secretEnv"}, reach: reachAsks},
	{on: "containers.stack", fields: []string{"env", "secretEnv"}, reach: reachAsks},
	// A catalog's keys are those whose signature on its index the panel
	// trusts, so they decide which recipes it installs from wherever the
	// index comes, with root's reach on the server.
	{on: "core.catalog", fields: []string{"url", "mirrors", "keys"}, reach: reachAsks},
	{on: "core.addon", fields: []string{"package"}, reach: reachAsks},
	{on: "core.account_addon", fields: []string{"package"}, reach: reachAsks},
	{on: "core.update_settings", fields: []string{"mirrors"}, reach: reachAsks},
	{on: "core.signin_provider", reach: reachAsks},
	{on: "core.publication", fields: []string{"upstream"}, reach: reachAsks},
	{on: "builder.cache", fields: []string{"registry"}, reach: reachAsks},
	{on: "builder.recipe", fields: []string{"checks"}, reach: reachAsks},
	{on: "containers.app", fields: []string{"image", "registry"}, reach: reachAsks},
	{on: "containers.stack", fields: []string{"compose", "registry"}, reach: reachAsks},
	{on: "containers.engine", fields: []string{"registryMirrors"}, reach: reachAsks},
	{on: "home.oidc_client", fields: []string{"redirectUris", "logoutUris"}, reach: reachAsks},
	{on: "home.sso_app", fields: []string{"upstream"}, reach: reachAsks},
	{on: "home.ups", fields: []string{"host"}, reach: reachAsks},
	{on: "home.mesh", fields: []string{"relay"}, reach: reachAsks},
	{on: "dns.settings", fields: []string{"resolver.forwarders"}, reach: reachAsks},
	{on: "dns.secondary", fields: []string{"addresses"}, reach: reachAsks},
	{on: "dns.zone", fields: []string{"transfers"}, reach: reachAsks},
	// An outside DNS service's settings are its provider's own, free-form,
	// and can say where its API is, which gets the secret the connection
	// refers to: the service's token, and the zones' records.
	{on: "dns.connection", fields: []string{"settings", "secret"}, reach: reachAsks},
	{on: "home.dynamic_dns", fields: []string{"settings", "secret"}, reach: reachAsks},
	// The resolvers the mesh's devices ask every name they look up. Port
	// forwards, which send what arrives on to an address behind the server,
	// are the firewall's and openings', every change of which asks below.
	{on: "home.mesh", fields: []string{"nameservers"}, reach: reachAsks},
	{on: "network.settings", fields: []string{"mailProbe"}, reach: reachAsks},

	// Commands the server runs for a change, which can do whatever the
	// site, app or machine may, sending its data anywhere included: a
	// site's scheduled jobs, processes, build commands, the hooks around a
	// new release and a container site's command, and its own php.ini
	// lines, which can name the program PHP sends mail with and a script it
	// runs before every request, as the php.ini defaults of a runtime build
	// can for the commands run with it; an app's command, entrypoint and
	// health check; and the cloud-config a machine runs when it first boots.
	{on: "web.site", fields: []string{"schedules.command", "processes.command", "build.commands", "hooks", "container.command", "php.ini"}, reach: reachAsks},
	{on: "builder.recipe", fields: []string{"ini"}, reach: reachAsks},
	{on: "containers.app", fields: []string{"command", "entrypoint", "healthCheck.command", "healthCheck.shell"}, reach: reachAsks},
	{on: "vms.machine", fields: []string{"cloudInit.userData"}, reach: reachAsks},
	{on: "vms.template", fields: []string{"cloudInit.userData"}, reach: reachAsks},
	// What the file manager writes into an account's files is code its
	// sites may run, as a PHP file or a .user.ini that names a script PHP
	// runs before every request is: saving, unpacking, compressing,
	// copying, moving or renaming a file, putting an upload in place,
	// changing permissions, which can make a file run, and bringing one
	// back from the trash, which could be a web shell someone deleted.
	// Deleting one can lift what keeps a folder's files from being served,
	// as an .htaccess file does. None of them is a change set to preview.
	{on: "saveFilesContent", reach: reachAsks},
	{on: "extractFiles", reach: reachAsks},
	{on: "compressFiles", reach: reachAsks},
	{on: "copyFiles", reach: reachAsks},
	{on: "moveFiles", reach: reachAsks},
	{on: "renameFilesEntry", reach: reachAsks},
	{on: "finishFilesUpload", reach: reachAsks},
	{on: "changeFilesPermissions", reach: reachAsks},
	{on: "restoreFilesTrash", reach: reachAsks},
	{on: "trashFiles", reach: reachAsks},

	// Who may sign in, by what isn't a secret: the public keys that sign
	// in to an account's files, its shell, a machine or the VPN, the people
	// a shell access lets in with their own keys, and the addresses a
	// database user may connect from, which the firewall then lets in. A
	// key, a name or an address a prompt injection chose lets in whoever
	// holds it. Passwords and other secret values ask whatever their kind
	// (secretsField, planReaches), as does how an account's archive keeps
	// them: in plain text, every password and key of the account is in the
	// file whoever downloads it reads.
	{on: "files.sftp_user", fields: []string{"sshKeys"}, reach: reachAsks},
	{on: "files.shell", fields: []string{"keys", "people"}, reach: reachAsks},
	{on: "vms.machine", fields: []string{"cloudInit.sshKeys"}, reach: reachAsks},
	{on: "vms.template", fields: []string{"cloudInit.sshKeys"}, reach: reachAsks},
	{on: "home.vpn_peer", fields: []string{"publicKey"}, reach: reachAsks},
	{on: "databases.user", fields: []string{"remoteHosts"}, reach: reachAsks},
	{on: "backups.archive", fields: []string{"secrets"}, reach: reachAsks},
	// Actions that set a password from what the call gives, and those that
	// answer with a way in, shown once, which would hand it to whoever reads
	// the answer: a VPN peer's keys, a mesh user's pre-auth key and the
	// command that joins a device with it, a server's join token and the
	// command that joins it to the cluster, the token that signs in to a
	// mailbox's webmail and the link that signs in to a database's Adminer.
	{on: "setWebSitePassword", fields: []string{"password"}, reach: reachAsks},
	{on: "rotateDatabasesUserPassword", fields: []string{"password"}, reach: reachAsks},
	{on: "addHomeVpnPeer", reach: reachAsks},
	{on: "rekeyHomeVpnPeer", reach: reachAsks},
	{on: "createHomeMeshUserKey", reach: reachAsks},
	{on: "addClusterServer", reach: reachAsks},
	{on: "newClusterServerToken", reach: reachAsks},
	{on: "openMailWebmail", reach: reachAsks},
	{on: "openDatabasesDatabaseInAdminer", reach: reachAsks},

	// Who may reach the server and what it serves, and from where: the
	// firewall, whose allow and deny lists, blocked countries, rules, SSH
	// access, forwards and bans decide it for the whole server, lifting a
	// ban included; what resources asked it to open; the ports apps, stacks
	// and machines open and the web interfaces apps and stacks publish; the
	// networks peers may reach the VPN from, and what they reach through
	// it; who may watch a UPS; the paths an app behind the panel's sign-in
	// serves without it; who may reach a share, and over what; who may
	// reach a publication; a site's protected paths, whose names sign in
	// again with the passwords kept for them when they were taken off, the
	// addresses it lets in or keeps out, those that still see it during
	// maintenance and the origins whose pages may call it with its
	// visitors' cookies; and the senders whose mail skips the spam filter.
	// An address or a person a prompt injection chose gets in, and one
	// that opens a port or a path to everyone lets in whoever finds it.
	{on: "network.firewall", reach: reachAsks},
	{on: "network.opening", reach: reachAsks},
	{on: "containers.app", fields: []string{"ports", "web.publish"}, reach: reachAsks},
	{on: "containers.app", fields: []string{"web.access"}, keepsOut: true, reach: reachAsks},
	{on: "containers.stack", fields: []string{"openings", "web.publish"}, reach: reachAsks},
	{on: "containers.stack", fields: []string{"web.access"}, keepsOut: true, reach: reachAsks},
	{on: "vms.machine", fields: []string{"networks.forwards"}, reach: reachAsks},
	{on: "home.vpn", fields: []string{"from", "reach"}, keepsOut: true, reach: reachAsks},
	// The networks a mesh device routes for the others, which every device
	// of the mesh then reaches through it.
	{on: "approveHomeMeshRoutes", reach: reachAsks},
	{on: "home.ups", fields: []string{"share"}, keepsOut: true, reach: reachAsks},
	{on: "home.sso_app", fields: []string{"publicPaths"}, reach: reachAsks},
	{on: "shares.share", fields: []string{"guest", "access", "nfs.clients", "protocols"}, reach: reachAsks},
	{on: "core.publication", fields: []string{"access", "permission"}, keepsOut: true, reach: reachAsks},
	{on: "web.site", fields: []string{"rules.protected", "rules.access"}, keepsOut: true, reach: reachAsks},
	{on: "web.site", fields: []string{"rules.maintenance.allowFrom", "rules.cors"}, reach: reachAsks},
	{on: "mail.server", fields: []string{"spam.allowList"}, reach: reachAsks},
	{on: "mail.domain", fields: []string{"spam.allowList"}, reach: reachAsks},
	{on: "mail.mailbox", fields: []string{"spam.allowList"}, reach: reachAsks},
	// One of a site's encrypted environment variables, which tells its code
	// where to send mail, errors or data as the others do.
	{on: "setWebSiteSecret", fields: []string{"value"}, reach: reachAsks},

	// Where a domain's mail and visitors go: an MX record names the host
	// that gets the domain's mail. The records new zones get are added by
	// the DNS module's hooks to every zone made later, the assistant's own
	// included, and the name servers are those the zones that name them
	// send resolvers to.
	{on: "dns.record", reach: reachAsks},
	{on: "dns.zone", fields: []string{"records"}, reach: reachAsks},
	{on: "dns.settings", fields: []string{"defaultRecords"}, reach: reachAsks},
	{on: "dns.nameservers", fields: []string{"hosts"}, reach: reachAsks},
	// The name servers a zone or a secondary names itself, which the zone's
	// NS records add and which a parent zone this server serves delegates
	// a child zone to, so they answer for every name in it.
	{on: "dns.zone", fields: []string{"nameservers"}, reach: reachAsks},
	{on: "dns.secondary", fields: []string{"nameservers"}, reach: reachAsks},
	// The records the mail and network modules' hooks write from what a
	// change names: the servers a domain's SPF record lets send its mail,
	// the addresses its DMARC record has receivers report to, and the
	// address record a nameserver's address gets, which names the address
	// the change gives.
	{on: "mail.domain", fields: []string{"spf.include", "spf.ips", "dmarc.reportsTo"}, reach: reachAsks},
	{on: "network.address", fields: []string{"nameserver", "public"}, reach: reachAsks},

	// Resources made again, or settings put back, from a backup, an earlier
	// version, the panel's database before an update or what a migration
	// copied, none of which the call's arguments show: they could bring
	// back a forwarding, a relay or an address someone removed.
	{on: "restoreBackupsAccount", reach: reachAsks},
	// A restore of resources puts their settings back with their data,
	// such as a zone's records, in changes the backups module's hook adds.
	{on: "backups.restore", fields: []string{"resources"}, reach: reachAsks},
	{on: "importMigrationAccounts", reach: reachAsks},
	{on: "rollbackBuilderRecipe", reach: reachAsks},
	{on: "rollbackCoreUpdateSettings", reach: reachAsks},

	// A file put back from quarantine is one a scan found to hold a web
	// shell or malware, code that can take commands from or send data to
	// addresses the call doesn't show.
	{on: "restoreSecurityQuarantined", reach: reachAsks},
	// Leaving safe mode lets every add-on run again, whichever had safe
	// mode turned on.
	{on: "leaveSafeMode", reach: reachAsks},
	// Renewing a certificate now has the authority issue another for the
	// same names, which it does only a few times a week: renewals asked
	// for one after another would use those up, leaving the names without
	// a certificate when the next renewal is due, as it soon is for the
	// short-lived ones of the panel's addresses.
	{on: "renewEdgeCertificate", reach: reachAsks},
	// With a new authority, browsers warn about the panel on every device
	// again until someone sees to each of them.
	{on: "replaceCertificateAuthority", reach: reachAsks},

	// Add-ons' kinds and actions, whose fields aren't known until the
	// add-on is installed, so no rule here can say which reach an address.
	{on: "createSchemaKindResource", reach: reachAsks},
	{on: "updateSchemaKindResource", reach: reachAsks},
	{on: "runSchemaKindAction", reach: reachAsks},

	// Workflows, whose steps make changes of any kind, which no rule here
	// reads inside a workflow, and whose notifications can email an
	// address. An import's workflow is in its YAML, and a run, or an
	// approval that lets one go on, makes changes the call doesn't show.
	{on: "automations.workflow", fields: []string{"steps", "onFailure"}, reach: reachAsks},
	{on: "importAutomationsWorkflow", reach: reachAsks},
	{on: "runAutomationsWorkflow", reach: reachAsks},
	{on: "approveAutomationsWorkflow", reach: reachAsks},

	// The rules other changes follow: a policy's rules can fill in or
	// override any field of every later change, a forwarding or a relay
	// included, the assistant's own changes too, and a module's settings are
	// free-form, holding hosting's support address, which customers' emails
	// and pages show, and the assistant's own settings.
	{on: "core.policy", reach: reachAsks},
	{on: "core.account_policy", reach: reachAsks},
	{on: "core.reseller_policy", reach: reachAsks},
	{on: "core.module", fields: []string{"settings"}, reach: reachAsks},

	// What the panel asks the person to accept is theirs to accept: a
	// license that isn't open source, whether a catalog item's, an add-on's
	// or that of an assistant terminal's program; the permissions an add-on
	// asks for, which can let it read secrets, reach hosts or loosen what
	// hooks may do; the risks of an app or a stack that runs privileged,
	// controls the container engine or uses the server's own network, any of
	// which can take the server over; and what a database server's
	// compatibility check warns about before it switches engines.
	{on: "installCatalogItem", fields: []string{"acceptLicense"}, reach: reachAsks},
	{on: "upgradeInstallation", fields: []string{"acceptLicense"}, reach: reachAsks},
	{on: "installMarketplaceAddon", fields: []string{"acceptLicense"}, reach: reachAsks},
	{on: "upgradeMarketplaceAddon", fields: []string{"acceptLicense"}, reach: reachAsks},
	{on: "ai.terminal", fields: []string{"acceptTerms"}, reach: reachAsks},
	{on: "core.addon", fields: []string{"approved"}, reach: reachAsks},
	{on: "core.account_addon", fields: []string{"approved"}, reach: reachAsks},
	{on: "containers.app", fields: []string{"acceptRisks"}, reach: reachAsks},
	{on: "containers.stack", fields: []string{"acceptRisks"}, reach: reachAsks},
	{on: "switchEngineDatabasesServer", fields: []string{"acceptWarnings"}, reach: reachAsks},

	// An installation's record written by hand rather than through the
	// catalog: upgrading and uninstalling it act on the recipe and the
	// resources it names, which the call carries but doesn't show as
	// changes. Installing, upgrading and uninstalling through the catalog
	// are judged by what their change sets hold (planReaches).
	{on: "createCoreInstallation", reach: reachAsks},
	{on: "updateCoreInstallation", reach: reachAsks},
	{on: "createCoreServerInstallation", reach: reachAsks},
	{on: "updateCoreServerInstallation", reach: reachAsks},
}

// rulesFor are the rules about an operation: its kind's, or its own.
func rulesFor(kind, id string) []reachRule {
	var out []reachRule
	for _, r := range reachRules {
		if (kind != "" && r.on == kind) || r.on == id {
			out = append(out, r)
		}
	}
	return out
}

// endsWith reports whether a field's path ends with the segments of field.
func endsWith(path, field string) bool {
	return path == field || strings.HasSuffix(path, "."+field)
}

// secretsField is where a call's body carries the values of its kind's
// secret fields, apart from the settings: the passwords people and
// machines sign in with, the keys that encrypt, sign or let a peer in, and
// the tokens of services elsewhere. A value a call sets or clears there is
// one the conversation chose, which whoever wrote what the model read
// could know or have chosen, so such a call waits for the person's
// approval whatever its kind.
const secretsField = "body.secrets"

// setsSecret reports whether a call's body sets or clears the value of a
// secret field.
func setsSecret(args map[string]json.RawMessage) bool {
	var body struct {
		Secrets map[string]json.RawMessage `json:"secrets"`
	}
	return len(args["body"]) > 0 && json.Unmarshal(args["body"], &body) == nil && len(body.Secrets) > 0
}

// carriesSecrets reports whether a change previewed for a call carries
// secret values, which previews don't keep, so its preview can't be
// applied and the person makes the change from its form in the panel
// instead: the call set or cleared one, or a change it asked for sets one,
// as an action that makes a token or a recipe that passes a password on
// does. body is what the call answered: a change set, or an answer that
// holds one.
func carriesSecrets(args map[string]json.RawMessage, body []byte) bool {
	if setsSecret(args) {
		return true
	}
	var answer struct {
		Changes   []changeset.ResourceChange `json:"changes"`
		ChangeSet *struct {
			Changes []changeset.ResourceChange `json:"changes"`
		} `json:"changeSet"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return false
	}
	changes := answer.Changes
	if answer.ChangeSet != nil {
		changes = append(changes, answer.ChangeSet.Changes...)
	}
	for _, c := range changes {
		if c.Source.Type != "" && c.Source != changeset.RequestSource {
			continue
		}
		if slices.ContainsFunc(c.Diff, func(d changeset.FieldDiff) bool { return d.Sensitive }) {
			return true
		}
	}
	return false
}

// classify says what an operation's input fields reach: whether a field
// is one no tool may take, whether every call asks, and the fields that
// make a call ask.
func classify(kind, id string, paths []string) (denied, always bool, asksFor []string) {
	if slices.Contains(paths, secretsField) {
		asksFor = append(asksFor, secretsField)
	}
	for _, r := range rulesFor(kind, id) {
		if len(r.fields) == 0 {
			if r.reach == reachDenied {
				return true, false, nil
			}
			always = true
			continue
		}
		for _, p := range paths {
			for _, f := range r.fields {
				if !endsWith(strings.ReplaceAll(p, "[]", ""), f) {
					continue
				}
				if r.reach == reachDenied {
					return true, false, nil
				}
				if !slices.Contains(asksFor, p) {
					asksFor = append(asksFor, p)
				}
			}
		}
	}
	slices.Sort(asksFor)
	return false, always, asksFor
}

// asks reports whether a call of the tool waits for the person's
// approval whatever the conversation's mode: every call of it does, the
// call sets a field a rule names, such as one that reaches an address it
// names or accepts something for the person, or it sets or clears a
// secret. The call's arguments are read whole, so a field the tool's
// schema left out of what it describes still counts.
func (t Tool) asks(args map[string]json.RawMessage) bool {
	fields, always := t.askedFor(args)
	return always || len(fields) > 0
}

// askedFor says why a call of the tool waits for the person's approval
// whatever the conversation's mode: every call of it does, or the call
// sets the fields it returns, secretsField among them when it sets or
// clears a secret. A field is named by its path when the tool's schema has
// it, and by the rule's field otherwise, as the keys around it are the
// caller's own words.
func (t Tool) askedFor(args map[string]json.RawMessage) (fields []string, always bool) {
	if !t.Mutating {
		return nil, false
	}
	if t.Approval {
		return nil, true
	}
	if setsSecret(args) {
		fields = append(fields, secretsField)
	}
	set := setPaths(args)
	for _, r := range rulesFor(t.Kind, t.Name) {
		if len(r.fields) == 0 {
			return nil, true
		}
		for _, f := range r.fields {
			for _, p := range set {
				if !endsWith(p, f) {
					continue
				}
				name := p
				if !slices.ContainsFunc(t.AsksFor, func(a string) bool { return strings.ReplaceAll(a, "[]", "") == p }) {
					name = f
				}
				if !slices.Contains(fields, name) {
					fields = append(fields, name)
				}
			}
		}
	}
	slices.Sort(fields)
	return fields, false
}

// approvalReason says why a call waits for the person's approval whatever
// the conversation's mode, as the MCP server tells the app: the fields the
// call sets that make it wait, or that every call of the tool does. It is
// empty for a call that doesn't wait.
func (t Tool) approvalReason(args map[string]json.RawMessage) string {
	fields, always := t.askedFor(args)
	switch {
	case always:
		return "Every change " + t.Name + " makes needs your approval"
	case len(fields) > 0:
		return "This change sets " + strings.Join(fields, ", ") + ", which needs your approval"
	}
	return ""
}

// planReaches finds a change of a planned change set that the reach rules
// guard, which the call's arguments alone don't show: a composite
// operation, such as installing a catalog item, asks for changes of other
// kinds than its own, and hooks fill in what a request leaves out, as a
// policy's rules can. It finds any change of a kind no tool changes
// (deniedKinds), and of the changes the call asked for, as they were
// planned, one of a kind every change of which asks, an add-on's kind
// among them, one that sets, changes or clears a secret field, or one that
// gives a field a rule names a value the field didn't hold, whether the
// rule asks or denies. An array or object is a value of its field whole
// (fieldValues), so any change of what it holds gives the field a new
// value, removing one of several addresses too, while emptying the field
// or removing the resource reaches nothing, but for the fields where fewer
// values let more in (keepsOut), which a change that takes a value from
// reaches as one that gives them one does: emptying a deny list, or the
// networks SSH is open to, lets everyone in.
//
// A secret's value never shows in the change set, only that its field
// changed, so a password a recipe's input or an action's took from the
// call can't be told from one the panel made: both wait for the person,
// as new ways in, which an action such as adding a VPN peer also hands
// back in its answer.
//
// What hooks add for the changes asked for, such as the records of a new
// site's domain, is the panel's own doing from what the call shows, and
// isn't judged here: a hook's change follows the change asked for and the
// settings it reads, so the rules guard those instead, as they do the mail
// hostname that every domain's MX names and the records new zones get.
// kinds are the panel's, which tell an add-on's kinds apart. It returns the
// change's kind and the field, which is empty for a kind every change of
// which asks.
func planReaches(cs *changeset.ChangeSet, kinds *store.KindRegistry) (kind, field string, found bool) {
	for _, c := range cs.Changes {
		if deniedKinds[c.Kind] {
			return c.Kind, "", true
		}
		if c.Op == changeset.OpDelete || c.Source.Type != "" && c.Source != changeset.RequestSource {
			continue
		}
		if addonKind(kinds, c.Kind) {
			return c.Kind, "", true
		}
		for _, d := range c.Diff {
			if d.Sensitive {
				return c.Kind, d.Path, true
			}
		}
		var before, after map[string][]string
		for _, r := range rulesFor(c.Kind, "") {
			if len(r.fields) == 0 {
				return c.Kind, "", true
			}
			if after == nil {
				before, after = fieldValues(c.Before), fieldValues(c.After)
			}
			for _, f := range r.fields {
				if gains(before, after, f) || r.keepsOut && gains(after, before, f) {
					return c.Kind, f, true
				}
			}
		}
	}
	return "", "", false
}

// addonKind reports whether a kind is one an add-on adds, whose fields no
// rule here can know, so every change of it asks, as creating or changing
// one through its own operations does.
func addonKind(kinds *store.KindRegistry, kind string) bool {
	if kinds == nil {
		kinds = store.Kinds()
	}
	k, ok := kinds.Get(kind)
	if !ok {
		return false
	}
	_, schema := k.(store.SchemaKind)
	return schema
}

// gains reports whether a document's fields ending with field hold a value
// after a change that none of them held before.
func gains(before, after map[string][]string, field string) bool {
	for p, values := range after {
		if !endsWith(p, field) {
			continue
		}
		for _, v := range values {
			if !slices.Contains(before[p], v) {
				return true
			}
		}
	}
	return false
}

// fieldValues lists the values of a document's fields that hold something,
// by path, as setPaths reads a call's arguments: elements of arrays share
// their array's path, and whatever is nested deeper than maxArgDepth
// counts as a value of its own. An array or object is also a value of its
// path, whole, so removing one of its elements or members gives the path a
// value it didn't hold: some removals reach further, such as of a flag that
// turns a relay off, which no rule could tell from the others.
func fieldValues(raw json.RawMessage) map[string][]string {
	out := map[string][]string{}
	var doc any
	if len(raw) == 0 || json.Unmarshal(raw, &doc) != nil {
		return out
	}
	var walk func(v any, path string, depth int) bool
	walk = func(v any, path string, depth int) bool {
		set := false
		switch t := v.(type) {
		case nil:
			return false
		case bool:
			set = t
		case float64:
			set = t != 0
		case string:
			set = t != ""
		case []any:
			for _, e := range t {
				set = (depth >= maxArgDepth || walk(e, path, depth+1)) || set
			}
		case map[string]any:
			for k, e := range t {
				p := k
				if path != "" {
					p = path + "." + k
				}
				set = (depth >= maxArgDepth || walk(e, p, depth+1)) || set
			}
		}
		if set && path != "" {
			b, _ := json.Marshal(v)
			out[path] = append(out[path], string(b))
		}
		return set
	}
	walk(doc, "", 0)
	return out
}

// maxArgDepth bounds how deep a call's arguments are read.
const maxArgDepth = 16

// setPaths lists the paths of the arguments that hold something: a value
// that isn't null, empty, false or zero, or an object or array with one
// inside. Elements of arrays share their array's path. Whatever is nested
// deeper than maxArgDepth counts as set.
func setPaths(args map[string]json.RawMessage) []string {
	var out []string
	var walk func(v any, path string, depth int) bool
	walk = func(v any, path string, depth int) bool {
		set := false
		switch t := v.(type) {
		case nil:
			return false
		case bool:
			set = t
		case float64:
			set = t != 0
		case string:
			set = t != ""
		case []any:
			for _, e := range t {
				set = (depth >= maxArgDepth || walk(e, path, depth+1)) || set
			}
		case map[string]any:
			for k, e := range t {
				set = (depth >= maxArgDepth || walk(e, path+"."+k, depth+1)) || set
			}
		}
		if set {
			out = append(out, path)
		}
		return set
	}
	for k, raw := range args {
		var v any
		if json.Unmarshal(raw, &v) == nil {
			walk(v, k, 0)
		}
	}
	return out
}

// maxSchemaDepth bounds how deep a schema's fields are listed.
const maxSchemaDepth = 24

// schemaPaths lists the paths of every field a schema describes, with
// the component schemas it refers to followed however deep they go, up to
// maxSchemaDepth, and each followed once on a path. Array elements add []
// to their array's path.
func schemaPaths(raw json.RawMessage, components map[string]json.RawMessage, prefix string) []string {
	var out []string
	var walk func(raw json.RawMessage, path string, depth int, seen []string)
	walk = func(raw json.RawMessage, path string, depth int, seen []string) {
		if depth > maxSchemaDepth || len(raw) == 0 {
			return
		}
		var s struct {
			Ref        string                     `json:"$ref"`
			Properties map[string]json.RawMessage `json:"properties"`
			Items      json.RawMessage            `json:"items"`
			Additional json.RawMessage            `json:"additionalProperties"`
			AnyOf      []json.RawMessage          `json:"anyOf"`
			OneOf      []json.RawMessage          `json:"oneOf"`
			AllOf      []json.RawMessage          `json:"allOf"`
		}
		if json.Unmarshal(raw, &s) != nil {
			return
		}
		if s.Ref != "" {
			name := strings.TrimPrefix(s.Ref, "#/components/schemas/")
			if slices.Contains(seen, name) {
				return
			}
			walk(components[name], path, depth+1, append(seen, name))
			return
		}
		for _, sub := range slices.Concat(s.AnyOf, s.OneOf, s.AllOf) {
			walk(sub, path, depth+1, seen)
		}
		if len(s.Items) > 0 && s.Items[0] == '{' {
			walk(s.Items, path+"[]", depth+1, seen)
		}
		if len(s.Additional) > 0 && s.Additional[0] == '{' {
			walk(s.Additional, path+"{}", depth+1, seen)
		}
		names := make([]string, 0, len(s.Properties))
		for name := range s.Properties {
			if name != "$schema" {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		for _, name := range names {
			p := name
			if path != "" {
				p = path + "." + name
			}
			out = append(out, p)
			walk(s.Properties[name], p, depth+1, seen)
		}
	}
	walk(raw, prefix, 0, nil)
	return out
}
