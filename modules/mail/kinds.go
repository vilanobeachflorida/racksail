package mail

import (
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// RelaySettings is a provider mail goes out through instead of straight to
// the recipients' servers, as when a cloud provider blocks port 25.
type RelaySettings struct {
	Host     string `json:"host,omitempty" maxLength:"253" doc:"The provider's submission server; mail goes straight to the recipients' servers when empty" example:"smtp.relay.example"`
	Port     int    `json:"port,omitempty" minimum:"1" maximum:"65535" doc:"Its port: 587 when left out"`
	Username string `json:"username,omitempty" maxLength:"254" doc:"The user name the provider gave, if it wants one"`
	Password string `json:"password,omitempty" doc:"The provider's password; send its value in the change's secrets, as relay.password"`
}

// Limits are how much mail may go out.
type Limits struct {
	MailboxPerHour       int `json:"mailboxPerHour,omitempty" minimum:"0" maximum:"1000000" doc:"Messages one mailbox may send in an hour, each recipient counting once; 200 when left out, and 0 means no cap only for mailboxes and domains that say so"`
	AccountPerHour       int `json:"accountPerHour,omitempty" minimum:"0" maximum:"10000000" doc:"Messages all of an account's mailboxes may send together in an hour; 1000 when left out"`
	LocalPerHour         int `json:"localPerHour,omitempty" minimum:"0" maximum:"1000000" doc:"Messages an account's sites and scripts may send through the local mail command in an hour; 200 when left out"`
	RecipientsPerMessage int `json:"recipientsPerMessage,omitempty" minimum:"0" maximum:"10000" doc:"Recipients one message may have; 100 when left out"`
}

// SpamSettings say how incoming mail is filtered.
type SpamSettings struct {
	JunkScore       float64  `json:"junkScore,omitempty" minimum:"0" maximum:"100" doc:"The spam score above which mail goes to the Junk folder; 6 when left out"`
	QuarantineScore float64  `json:"quarantineScore,omitempty" minimum:"0" maximum:"100" doc:"The score above which mail is held in quarantine for someone to release or delete; 15 when left out"`
	RejectScore     float64  `json:"rejectScore,omitempty" minimum:"0" maximum:"1000" doc:"The score above which mail is refused before it is accepted; 30 when left out"`
	Greylisting     bool     `json:"greylisting,omitempty" doc:"Asks unknown senders whose mail looks doubtful to try again a few minutes later, which most spam never does"`
	AllowList       []string `json:"allowList,omitempty" maxItems:"1000" doc:"Senders, as addresses or @domains, whose mail is never treated as spam"`
	BlockList       []string `json:"blockList,omitempty" maxItems:"1000" doc:"Senders, as addresses or @domains, whose mail is always refused"`
}

// Protocols say how mail clients reach the server, beyond IMAP and
// submission, which are always there.
type Protocols struct {
	POP3 bool `json:"pop3,omitempty" doc:"Lets clients collect mail over POP3, on ports 110 and 995"`
	JMAP bool `json:"jmap,omitempty" doc:"Lets clients reach mail over JMAP, through the edge at the mail hostname"`
}

// ServerSpec is the mail server's settings: what applies to every domain.
type ServerSpec struct {
	Hostname       string        `json:"hostname,omitempty" maxLength:"253" doc:"The mail server's name: the MX of every domain, what it greets other servers with, and the name its certificate is for; the server's own name when left out" example:"mail.example.com"`
	Postmaster     []string      `json:"postmaster,omitempty" maxItems:"10" doc:"Where mail to postmaster and abuse at the mail hostname goes, and bounces of the panel's own mail"`
	PlatformSender string        `json:"platformSender,omitempty" maxLength:"254" doc:"The address the panel's notifications and customer emails come from; racksail at the mail hostname when left out"`
	MessageSizeMB  int           `json:"messageSizeMB,omitempty" minimum:"1" maximum:"200" doc:"The largest message the server takes or sends, in MB; 50 when left out"`
	Relay          RelaySettings `json:"relay,omitzero" doc:"A provider all outgoing mail goes through"`
	Limits         Limits        `json:"limits,omitzero" doc:"How much mail may go out"`
	Spam           SpamSettings  `json:"spam,omitzero" doc:"How incoming mail is filtered for spam"`
	Protocols      Protocols     `json:"protocols,omitzero" doc:"How mail clients reach the server beyond IMAP and submission"`
	ReportDays     int           `json:"reportDays,omitempty" minimum:"1" maximum:"3650" doc:"How long DMARC and TLS reports are kept, in days; 180 when left out"`
}

// ServerCertificate is the certificate mail clients and servers see.
type ServerCertificate struct {
	Chain    string    `json:"chain,omitempty" doc:"Where the certificate chain Postfix and Cyrus read is"`
	Key      string    `json:"key,omitempty" doc:"Where its private key is"`
	Trusted  bool      `json:"trusted,omitempty" doc:"Whether it comes from a public authority through the edge, rather than the server's own self-signed one"`
	NotAfter time.Time `json:"notAfter,omitzero" doc:"When it expires"`
	Error    string    `json:"error,omitempty" doc:"Why a trusted certificate couldn't be had"`
}

// ServerStatus is what the reconciler last saw of the mail server.
type ServerStatus struct {
	store.Status
	Hostname    string            `json:"hostname,omitempty" doc:"The mail hostname in use"`
	Certificate ServerCertificate `json:"certificate,omitzero" doc:"The certificate in use"`
	Services    []ServiceState    `json:"services,omitempty" doc:"The state of each of the mail services"`
	// ZonesCheckedAt is when the mail hostname's records were last asked
	// for in the zones made since; the next reconcile asks from then.
	ZonesCheckedAt *time.Time `json:"zonesCheckedAt,omitempty" doc:"When the mail hostname's records last went into the zones made since they were looked for before"`
}

// ServiceState is how one service of the mail server is doing.
type ServiceState struct {
	Unit   string `json:"unit" doc:"The systemd unit"`
	Active string `json:"active" doc:"Its state, such as active or failed"`
}

// QueueInput names messages in the mail queue.
type QueueInput struct {
	IDs []string `json:"ids,omitempty" maxItems:"1000" doc:"The queue IDs of the messages; every message in the queue when left out"`
}

// QueueOutput is how many messages an action on the queue reached.
type QueueOutput struct {
	Messages int `json:"messages" doc:"How many messages the action reached"`
}

// SendTestInput says who gets a test message.
type SendTestInput struct {
	To   string `json:"to" minLength:"3" maxLength:"254" doc:"Who gets the test message" example:"you@example.org"`
	From string `json:"from,omitempty" maxLength:"254" doc:"Who it comes from; the panel's own address when left out"`
}

// SendTestOutput is how the test went.
type SendTestOutput struct {
	MessageID string `json:"messageId" doc:"The test message's Message-ID, which the message trace finds it by"`
}

// DKIMSettings say how a domain's mail is signed.
type DKIMSettings struct {
	Mode      string `json:"mode,omitempty" enum:"on,off" doc:"on signs the domain's outgoing mail; on when left out"`
	Algorithm string `json:"algorithm,omitempty" enum:"rsa,ed25519" doc:"The key's algorithm: rsa, which every receiver checks, unless set"`
	Bits      int    `json:"bits,omitempty" enum:"1024,2048,3072,4096" doc:"The size of an RSA key; 2048 when left out"`
	Selector  string `json:"selector,omitempty" maxLength:"63" doc:"The selector mail is signed with now; the rotation actions change it" example:"rs1"`
	// Next is published before it signs, so receivers find the key the
	// moment signing moves to it.
	Next string `json:"next,omitempty" maxLength:"63" doc:"A new selector being published, which rotating again starts signing with"`
	// Previous stays published for mail signed before the rotation.
	Previous        string    `json:"previous,omitempty" maxLength:"63" doc:"The selector mail was signed with before the last rotation, still published for mail on its way"`
	RotateEveryDays int       `json:"rotateEveryDays,omitempty" minimum:"0" maximum:"3650" doc:"Rotates the key on its own this often; only by hand when left out"`
	RotatedAt       time.Time `json:"rotatedAt,omitzero" doc:"When the key last changed"`
}

// SPFSettings say which servers may send for a domain.
type SPFSettings struct {
	Policy  string   `json:"policy,omitempty" enum:"softfail,fail,neutral" doc:"What receivers do with mail from other servers: softfail (~all) when left out, fail (-all) or neutral (?all)"`
	Include []string `json:"include,omitempty" maxItems:"8" doc:"Other senders' SPF records to include, such as a newsletter service's"`
	IPs     []string `json:"ips,omitempty" maxItems:"32" doc:"Further addresses or networks that send the domain's mail"`
}

// DMARCSettings say what receivers do with mail that fails SPF and DKIM.
type DMARCSettings struct {
	Policy    string   `json:"policy,omitempty" enum:"none,quarantine,reject" doc:"What receivers do with mail that isn't the domain's: none only reports, quarantine sends it to spam, reject refuses it; none when left out"`
	Percent   int      `json:"percent,omitempty" minimum:"1" maximum:"100" doc:"The share of failing mail the policy applies to; 100 when left out"`
	Reports   string   `json:"reports,omitempty" enum:"on,off" doc:"on asks receivers for daily reports, which the panel collects and shows; on when left out"`
	Alignment string   `json:"alignment,omitempty" enum:"relaxed,strict" doc:"relaxed lets subdomains count as the domain, strict doesn't; relaxed when left out"`
	ReportsTo []string `json:"reportsTo,omitempty" maxItems:"5" doc:"Further addresses that get the reports, such as a DMARC service's"`
}

// MTASTSSettings say whether other servers must use TLS to send here.
type MTASTSSettings struct {
	Mode       string `json:"mode,omitempty" enum:"off,testing,enforce" doc:"testing asks servers to report TLS failures, enforce to refuse to send without TLS, off publishes no policy; testing when left out"`
	MaxAgeDays int    `json:"maxAgeDays,omitempty" minimum:"1" maximum:"365" doc:"How long servers keep the policy, in days; 7 when left out"`
}

// DomainSpam are a domain's own allow and block lists.
type DomainSpam struct {
	AllowList []string `json:"allowList,omitempty" maxItems:"1000" doc:"Senders, as addresses or @domains, whose mail to the domain is never spam"`
	BlockList []string `json:"blockList,omitempty" maxItems:"1000" doc:"Senders, as addresses or @domains, whose mail to the domain is dropped without being delivered"`
}

// DomainSpec is a domain that receives mail.
type DomainSpec struct {
	Name            string         `json:"name" minLength:"3" maxLength:"253" doc:"The domain mail is received for" example:"example.com"`
	CatchAll        string         `json:"catchAll,omitempty" maxLength:"254" doc:"Where mail to addresses of the domain nobody has goes; refused when left out"`
	Suspended       bool           `json:"suspended,omitempty" doc:"Keeps receiving the domain's mail, but nobody signs in to its mailboxes or sends from them"`
	DNS             string         `json:"dns,omitempty" enum:"auto,manual" doc:"auto keeps the domain's mail records in the DNS of this server when it serves the zone; manual leaves them to you; auto when left out"`
	DKIM            DKIMSettings   `json:"dkim,omitzero" doc:"How the domain's mail is signed"`
	SPF             SPFSettings    `json:"spf,omitzero" doc:"Which servers may send for the domain"`
	DMARC           DMARCSettings  `json:"dmarc,omitzero" doc:"What receivers do with mail that fails SPF and DKIM"`
	MTASTS          MTASTSSettings `json:"mtaSts,omitzero" doc:"Whether other servers must use TLS to send here"`
	TLSReports      string         `json:"tlsReports,omitempty" enum:"on,off" doc:"on asks other servers to report TLS problems sending here; on when left out"`
	ClientSetup     string         `json:"clientSetup,omitempty" enum:"on,off" doc:"on sets mail clients up from just an address: Thunderbird's autoconfig, Outlook's autodiscover and Apple's profiles; on when left out"`
	Webmail         string         `json:"webmail,omitempty" enum:"on,off" doc:"on serves webmail at webmail. the domain, once webmail is set up; on when left out"`
	OutboundAddress string         `json:"outboundAddress,omitempty" maxLength:"45" doc:"One of the server's addresses for outgoing mail that the domain's mail leaves from; the shared one when left out" example:"203.0.113.25"`
	Relay           RelaySettings  `json:"relay,omitzero" doc:"A provider the domain's mail goes out through, instead of the server's"`
	SendPerHour     int            `json:"sendPerHour,omitempty" minimum:"0" maximum:"1000000" doc:"Messages each of the domain's mailboxes may send in an hour; the server's limit when left out"`
	DefaultQuotaMB  int            `json:"defaultQuotaMB,omitempty" minimum:"0" maximum:"10000000" doc:"The quota of the domain's mailboxes that set none, in MB; no quota when left out"`
	Spam            DomainSpam     `json:"spam,omitzero" doc:"The domain's own allow and block lists"`
}

// DKIMKey is a published key of a domain.
type DKIMKey struct {
	Selector  string `json:"selector" doc:"The key's selector"`
	Algorithm string `json:"algorithm" doc:"rsa or ed25519"`
	State     string `json:"state" enum:"signing,published,retiring" doc:"signing signs mail now, published waits to, retiring stays for mail on its way"`
	Record    string `json:"record" doc:"The TXT record publishing it, at <selector>._domainkey"`
}

// ExpectedRecord is a DNS record a domain needs for mail.
type ExpectedRecord struct {
	Name    string `json:"name" doc:"The record's name"`
	Type    string `json:"type" doc:"Its type"`
	Value   string `json:"value" doc:"Its value, as a zone file writes it"`
	Purpose string `json:"purpose" enum:"mx,spf,dkim,dmarc,mta-sts,tls-rpt,client-setup,webmail" doc:"What the record is for"`
	// Managed says this server's DNS keeps it; otherwise it has to be
	// made where the domain's DNS is hosted.
	Managed bool `json:"managed,omitempty" doc:"Whether this server's DNS keeps the record; otherwise make it where the domain's DNS is hosted"`
	// Conflict says why the zone can't have the record beside what it has.
	Conflict string `json:"conflict,omitempty" doc:"Why this server's DNS can't keep the record beside records already in the zone, which stay"`
}

// DomainStatus is what the reconciler last saw of a mail domain.
type DomainStatus struct {
	store.Status
	DKIM     []DKIMKey        `json:"dkim,omitempty" doc:"The domain's DKIM keys"`
	Records  []ExpectedRecord `json:"records,omitempty" doc:"The DNS records the domain needs for mail"`
	MTASTSID string           `json:"mtaStsId,omitempty" doc:"The ID of the MTA-STS policy published now"`
	// RotationDue says the key is older than the domain's rotation period.
	RotationDue bool `json:"rotationDue,omitempty" doc:"Whether the DKIM key is older than the domain asks for"`
	// Outbound is where the domain's mail leaves from now, which isn't the
	// address its settings name once that went to another account, as
	// Elsewhere says.
	Outbound  string `json:"outbound,omitempty" doc:"The server's address the domain's mail leaves from now: the one its settings name, its account's own or the server's for outgoing mail; empty when it leaves from the address of the default route"`
	Elsewhere bool   `json:"outboundElsewhere,omitempty" doc:"Whether the address the domain's settings name carries another account's mail now, so the domain's mail leaves from another"`
	// ZonesCheckedAt is when the domain last asked for its records in the
	// zones made since it asked before; the next reconcile asks from then.
	ZonesCheckedAt *time.Time `json:"zonesCheckedAt,omitempty" doc:"When the domain last put its records in the zones made since it looked before"`
}

// RotateOutput says what a DKIM rotation did.
type RotateOutput struct {
	Signing   string `json:"signing" doc:"The selector mail is signed with now"`
	Published string `json:"published,omitempty" doc:"A new selector being published, to sign with at the next rotation"`
}

// MailboxSpam is a mailbox's own spam settings.
type MailboxSpam struct {
	Filter          string   `json:"filter,omitempty" enum:"on,off" doc:"off lets every message through as it is; on when left out"`
	JunkScore       float64  `json:"junkScore,omitempty" minimum:"0" maximum:"100" doc:"The score above which mail goes to Junk for this mailbox; the server's when left out"`
	QuarantineScore float64  `json:"quarantineScore,omitempty" minimum:"0" maximum:"100" doc:"The score above which mail for this mailbox is held in quarantine; the server's when left out"`
	AllowList       []string `json:"allowList,omitempty" maxItems:"1000" doc:"Senders, as addresses or @domains, whose mail is never spam for this mailbox"`
	BlockList       []string `json:"blockList,omitempty" maxItems:"1000" doc:"Senders, as addresses or @domains, whose mail to this mailbox is dropped without being delivered"`
}

// MailboxSpec is a mailbox someone reads.
type MailboxSpec struct {
	Address      string      `json:"address" minLength:"3" maxLength:"254" doc:"The mailbox's address, which is also what its owner signs in with" example:"jo@example.com"`
	Name         string      `json:"name,omitempty" maxLength:"128" doc:"Who reads it, as mail clients show it" example:"Jo Doe"`
	Password     string      `json:"password,omitempty" doc:"The password; send its value in the change's secrets, as password"`
	PasswordHash string      `json:"passwordHash,omitempty" doc:"A password hash carried over from another server, such as {SHA512-CRYPT}$6$...; send its value in the change's secrets, as passwordHash. A new password replaces it."`
	QuotaMB      int         `json:"quotaMB,omitempty" minimum:"0" maximum:"10000000" doc:"How much mail the mailbox keeps, in MB; the domain's default when left out"`
	NoQuota      bool        `json:"noQuota,omitempty" doc:"Lifts any quota, the domain's default included"`
	Suspended    bool        `json:"suspended,omitempty" doc:"Keeps receiving mail, but nobody signs in or sends from it"`
	SendPerHour  int         `json:"sendPerHour,omitempty" minimum:"0" maximum:"1000000" doc:"Messages the mailbox may send in an hour; the domain's or the server's limit when left out"`
	ForwardTo    []string    `json:"forwardTo,omitempty" maxItems:"20" doc:"Addresses that also get a copy of every message"`
	KeepCopy     string      `json:"keepCopy,omitempty" enum:"yes,no" doc:"no keeps no copy of forwarded mail in the mailbox; yes when left out"`
	Spam         MailboxSpam `json:"spam,omitzero" doc:"The mailbox's own spam settings"`
}

// MailboxStatus is what the reconciler last saw of a mailbox.
type MailboxStatus struct {
	store.Status
	// Address is the address Cyrus keeps the mailbox under, which a new
	// address renames it from.
	Address    string    `json:"address,omitempty" doc:"The address Cyrus IMAP keeps the mailbox under"`
	UsedBytes  int64     `json:"usedBytes,omitempty" doc:"How much mail the mailbox keeps"`
	QuotaBytes int64     `json:"quotaBytes,omitempty" doc:"Its quota; none when left out"`
	LastLogin  time.Time `json:"lastLogin,omitzero" doc:"When its owner last signed in"`
}

// QuarantineInput names held messages.
type QuarantineInput struct {
	IDs []string `json:"ids" minItems:"1" maxItems:"500" doc:"The queue IDs of the held messages"`
}

// LearnInput names held messages to learn from.
type LearnInput struct {
	IDs []string `json:"ids" minItems:"1" maxItems:"500" doc:"The queue IDs of the held messages"`
	As  string   `json:"as" enum:"spam,ham" doc:"spam teaches the filter such mail is spam and deletes it; ham that it isn't and releases it"`
}

// AliasSpec is an address that forwards mail: to mailboxes here, which is
// an alias, or elsewhere, which is a forwarder.
type AliasSpec struct {
	Address      string   `json:"address" minLength:"3" maxLength:"254" doc:"The address mail comes to" example:"sales@example.com"`
	Destinations []string `json:"destinations" minItems:"1" maxItems:"100" doc:"Where it goes on to: mailboxes here, or addresses elsewhere"`
	Description  string   `json:"description,omitempty" maxLength:"200" doc:"What the address is for"`
}

// AliasStatus is what the reconciler last saw of an alias.
type AliasStatus struct {
	store.Status
	Forwarder bool `json:"forwarder,omitempty" doc:"Whether some of its mail leaves the server, rewritten with SRS"`
}

// AutoresponderSpec is a mailbox's automatic reply.
type AutoresponderSpec struct {
	Mailbox      store.ID  `json:"mailbox" doc:"The mailbox that replies"`
	Mode         string    `json:"mode,omitempty" enum:"on,off" doc:"off keeps the reply without sending it; on when left out"`
	Subject      string    `json:"subject" minLength:"1" maxLength:"200" doc:"The reply's subject" example:"Out of office"`
	Body         string    `json:"body" minLength:"1" maxLength:"10000" doc:"The reply's text"`
	Starts       time.Time `json:"starts,omitzero" doc:"When it starts replying; at once when left out"`
	Ends         time.Time `json:"ends,omitzero" doc:"When it stops; never when left out"`
	IntervalDays int       `json:"intervalDays,omitempty" minimum:"1" maximum:"30" doc:"How often one sender gets the reply, in days; once a day when left out"`
}

// ScriptStatus is what the reconciler last saw of a script kept for a
// mailbox.
type ScriptStatus struct {
	store.Status
	Script string `json:"script,omitempty" doc:"The Sieve script the mailbox runs, as the panel keeps it"`
}

// FilterRule is one rule of a mail filter: a test and what to do.
type FilterRule struct {
	Field  string `json:"field" enum:"from,to,subject,header,size,any" doc:"What is tested: the sender, the recipients, the subject, a header, the size, or any message"`
	Header string `json:"header,omitempty" maxLength:"100" doc:"The header tested, for field header" example:"List-Id"`
	Match  string `json:"match,omitempty" enum:"contains,is,matches,over,under" doc:"How: contains, is, matches with * and ?, or over and under a size in KB"`
	Value  string `json:"value,omitempty" maxLength:"500" doc:"What is tested for"`
	Action string `json:"action" enum:"move,copy,redirect,discard,flag,read,reject" doc:"What happens: move to a folder, copy to one, redirect to an address, discard, flag, mark read, or reject with a message"`
	Target string `json:"target,omitempty" maxLength:"500" doc:"The folder, address or rejection message the action takes"`
	// Stop ends the filters for the message after this rule.
	Stop bool `json:"stop,omitempty" doc:"Stops further rules for a message this rule matched"`
}

// FilterSpec is a mail filter of a mailbox.
type FilterSpec struct {
	Mailbox  store.ID     `json:"mailbox" doc:"The mailbox the filter sorts"`
	Name     string       `json:"name" minLength:"1" maxLength:"100" doc:"What the filter is called" example:"Newsletters"`
	Disabled bool         `json:"disabled,omitempty" doc:"Keeps the filter without running it"`
	Order    int          `json:"order,omitempty" minimum:"0" maximum:"10000" doc:"Filters run from the lowest order up"`
	Rules    []FilterRule `json:"rules,omitempty" maxItems:"100" doc:"The rules, run in order"`
	Script   string       `json:"script,omitempty" maxLength:"65536" doc:"A Sieve script of your own instead of rules"`
}

// AppPasswordSpec is a password for one device or app.
type AppPasswordSpec struct {
	Mailbox  store.ID  `json:"mailbox" doc:"The mailbox it signs in to"`
	Name     string    `json:"name" minLength:"1" maxLength:"100" doc:"What it is for, such as a phone" example:"Phone"`
	Password string    `json:"password,omitempty" doc:"The password; send its value in the change's secrets, as password"`
	Services []string  `json:"services,omitempty" maxItems:"5" doc:"What it may sign in to: smtp, imap, pop, sieve or http; all of them when left out"`
	Expires  time.Time `json:"expires,omitzero" doc:"When it stops working; never when left out"`
}

// AppPasswordStatus is what the reconciler last saw of an app password.
type AppPasswordStatus struct {
	store.Status
	LastUsed time.Time `json:"lastUsed,omitzero" doc:"When it last signed in"`
}

// IMAPSourceSettings is another server's mailbox to copy mail from.
type IMAPSourceSettings struct {
	Host     string `json:"host,omitempty" maxLength:"253" doc:"The other server's name" example:"mail.old-host.example"`
	Port     int    `json:"port,omitempty" minimum:"1" maximum:"65535" doc:"Its IMAP port: 993 when left out"`
	Security string `json:"security,omitempty" enum:"tls,starttls" doc:"tls when left out"`
	Username string `json:"username,omitempty" maxLength:"254" doc:"Who to sign in as there"`
	Password string `json:"password,omitempty" doc:"The password there; send its value in the change's secrets, as imap.password"`
	Insecure bool   `json:"insecure,omitempty" doc:"Accepts a certificate nobody signed, as old servers have"`
	// PrivateNetwork lets the copy reach a server on a private network;
	// otherwise accounts could reach what is behind this server.
	PrivateNetwork bool `json:"privateNetwork,omitempty" doc:"The other server is on a private network, such as one beside this server; only the server's admins may copy from one"`
}

// ImportSpec copies mail into a mailbox from another server or from
// Maildir folders.
type ImportSpec struct {
	Mailbox store.ID           `json:"mailbox" doc:"The mailbox mail is copied into"`
	Source  string             `json:"source" enum:"imap,maildir" doc:"Where the mail comes from: another server over IMAP, or Maildir folders on this server"`
	IMAP    IMAPSourceSettings `json:"imap,omitzero" doc:"The other server, for source imap"`
	Path    string             `json:"path,omitempty" maxLength:"1024" doc:"The Maildir's directory on this server, for source maildir" example:"/srv/racksail/accounts/acme/import/jo"`
	Folders []string           `json:"folders,omitempty" maxItems:"500" doc:"Only these folders; all of them when left out"`
}

// ImportStatus is how copying went.
type ImportStatus struct {
	store.Status
	Runs    int          `json:"runs,omitempty" doc:"How many times the mail was copied"`
	LastRun time.Time    `json:"lastRun,omitzero" doc:"When copying last finished"`
	Copied  int          `json:"copied,omitempty" doc:"Messages copied the last time"`
	Skipped int          `json:"skipped,omitempty" doc:"Messages the mailbox had already, the last time"`
	Folders []FolderInfo `json:"folders,omitempty" doc:"What happened to each folder the last time"`
	Job     store.ID     `json:"job,omitempty" doc:"The job copying now"`
}

// FolderInfo is what copying one folder did.
type FolderInfo struct {
	Name     string `json:"name" doc:"The folder"`
	Messages int    `json:"messages" doc:"Messages it has at the source"`
	Copied   int    `json:"copied,omitempty" doc:"Messages copied"`
	Skipped  int    `json:"skipped,omitempty" doc:"Messages the mailbox had already"`
	Error    string `json:"error,omitempty" doc:"Why the folder couldn't be copied"`
}

// ImportRunOutput names the job copying.
type ImportRunOutput struct {
	Job store.ID `json:"job" doc:"The job copying the mail, which reports its progress"`
}

// WebmailSpec is webmail for every mailbox: Roundcube as a managed site.
type WebmailSpec struct {
	Host         string   `json:"host,omitempty" maxLength:"253" doc:"Where webmail is served; webmail at the mail hostname when left out" example:"webmail.example.com"`
	ProductName  string   `json:"productName,omitempty" maxLength:"60" doc:"The name webmail shows; Webmail when left out"`
	Plugins      []string `json:"plugins,omitempty" maxItems:"20" doc:"Roundcube plugins to turn on beside the panel's own: managesieve, markasjunk, archive, zipdownload, newmail_notifier, emoticons or vcard_attachments; managesieve, markasjunk, archive and zipdownload when left out"`
	UploadMB     int      `json:"uploadMB,omitempty" minimum:"1" maximum:"200" doc:"The largest attachment, in MB; 25 when left out"`
	Theme        string   `json:"theme,omitempty" enum:"panel,roundcube" doc:"panel colors webmail like the panel's theme; roundcube keeps its own; panel when left out"`
	SessionHours int      `json:"sessionHours,omitempty" minimum:"1" maximum:"12" doc:"How long a webmail session lasts, in hours; 8 when left out"`
}

// WebmailStatus is what the reconciler last saw of webmail.
type WebmailStatus struct {
	store.Status
	URLs []string `json:"urls,omitempty" doc:"Where webmail is reached"`
}
