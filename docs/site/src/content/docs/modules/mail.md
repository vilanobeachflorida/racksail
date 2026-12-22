---
title: "Mail"
description: "Mail domains, mailboxes, aliases, forwarders, catch-alls, autoresponders, filters, spam, outbound relay, deliverability, message trace and webmail."
---

The mail module runs a complete mail server: it receives mail for your domains, keeps it in mailboxes people read from any mail app or in webmail, sends their mail out signed, and shows you where each message went. Find it under **Mail** in the navigation.

Nothing is installed until it's needed. Adding the first mail domain sets the mail server up; the first mailbox adds the mailbox store; POP3 and JMAP each add a package when you turn them on in the mail server's settings; webmail comes when you set it up.

| Service | What it does |
|---|---|
| Postfix | Sends and receives mail |
| Cyrus IMAP | Keeps the mailboxes and serves them over IMAP, POP3, ManageSieve and JMAP |
| Rspamd | Filters spam, signs outgoing mail with DKIM and keeps sending limits |
| Valkey | Rspamd's statistics, rate limits and caches, in an instance of its own with a password, apart from any other Valkey |
| The mail service | Checks passwords for Postfix and Cyrus, answers Postfix's lookups, rewrites forwarded senders and collects DMARC and TLS reports |
| Roundcube | Webmail, as a site the module keeps, asleep while nobody uses it |

Every change, from a new mailbox to releasing a message from quarantine, is previewed before it's made, like every change in the panel, and the audit log records it.

## Mail domains

A mail domain belongs to an account. **Add a mail domain** asks for its name and owner; everything else has a default you can change later on the domain's page. A customer can add the server's first mail domain: the mail server's own settings, its certificate and its hostname's records come right after, as the server's. The mail hostname itself is the server's, so only admins can give it to an account, whose own people then change that domain's settings as they do their other domains', and the panel's own addresses there, `racksail@` and `reports@`, are never anyone's mailbox or alias, and only the panel sends from them. Mail sites send without naming a sender comes from their user's address at the mail hostname, the one address there a site may send from while the hostname is the server's; once an admin gives the hostname to an account, any other address there is that account's alone. A domain in a DNS zone another account has on this server is only that account's to add, whoever asks. A domain another account's site or mail domain uses, or uses a name below, is that account's too, unless an admin who may manage both accounts adds it, as when the domain changes hands: mail sent on this server goes to its own mailboxes whatever the MX says, so whoever else had the domain would receive the mail that account's sites send.

| Setting | |
|---|---|
| Catch-all | Where mail to addresses of the domain that nobody has goes. Refused unless set |
| DNS | Automatic keeps the domain's mail records in this server's DNS when it serves the zone; manual leaves them to you |
| DKIM | Signs outgoing mail, with a 2048-bit RSA key unless you choose another size or Ed25519 |
| SPF | Which servers may send for the domain: this one, plus other senders' records and addresses you add, ending in `~all` unless you choose `-all` or `?all` |
| DMARC | What receivers do with mail that isn't the domain's: only report (the default), quarantine or reject, with daily reports collected here |
| MTA-STS | Asks other servers to send here over TLS: testing (the default) reports failures, enforce refuses to send without it |
| TLS reports | Asks other servers to report problems sending here over TLS |
| Mail app setup | Thunderbird's autoconfig, Outlook's autodiscover and Apple's profiles, so mail apps set themselves up from an address |
| Webmail | Webmail at `webmail.` and the domain, once webmail is set up |
| Sending | The address its mail leaves from, a relay of its own, and how many messages each mailbox may send in an hour |
| Default quota | The quota of mailboxes that set none |

**Suspend** keeps receiving the domain's mail, but nobody signs in to its mailboxes or sends from them until it's unsuspended.

### DNS records

The domain's page lists every record its mail needs: the MX, SPF, DKIM keys and DMARC records, MTA-STS and TLS reporting records, and the names mail apps look up. When this server's [DNS](../dns/) serves the zone, it keeps them itself, and a record that would clash with one already in the zone is shown with what it clashes with; nothing in the zone is overwritten. A zone created after the domain gets them too, and what you change in the zone afterwards stays as you left it: delete the domain's records to send its mail elsewhere, and they don't come back. Otherwise, copy each record to wherever the domain's DNS is hosted.

The mail hostname, such as `mail.example.com`, is every domain's MX and the name its certificate is for. When this server's DNS serves its zone, its address records are kept too, with the record that lets it take every domain's DMARC reports, `*._report._dmarc.` and the hostname, so no domain needs one there.

### DKIM keys

**Rotate the DKIM key**, in the domain's **Actions** menu, is two steps, so receivers find a new key before mail is signed with it. The first publishes a new key beside the one signing. The second, once DNS has it, signs with the new key and keeps the old one published for mail on its way; when this server keeps the domain's DNS, it can follow at once. **Retire the old DKIM key**, a few days later, stops publishing the old one. To rotate on a schedule, edit the domain's DKIM settings and say every how many days.

## Mailboxes

![The list of mailboxes, with the mail each one keeps against its quota, its last sign-in and its state](../../../assets/screenshots/mailboxes.png)

A mailbox has an address, which is also what its owner signs in with, a password and a quota. The password is kept in the panel's secret store, the mail service checks sign-ins against an Argon2id hash of it, and the panel never shows it again. A mailbox can also forward a copy of every message elsewhere, with or without keeping one, send no more than a number of messages an hour, and be suspended, which keeps its mail arriving but stops it signing in and sending.

The mailbox's page has its usage and last sign-in, and tabs for its quarantine, filters, automatic reply, app passwords, imports and the settings mail apps need.

**App passwords** let a phone or a mail program sign in with a password of its own, which you can take back without changing the mailbox's. Each can be kept to some services (sending, IMAP, POP3, filters or JMAP) and stop working on a date.

### Mail apps

Most mail apps set themselves up from the address alone. For those that don't:

| For | Port | Security |
|---|---|---|
| Reading mail (IMAP) | 993, or 143 | TLS, or STARTTLS |
| Sending mail | 465, or 587 | TLS, or STARTTLS |
| Filters (ManageSieve) | 4190 | STARTTLS |
| Collecting mail (POP3), when it's on | 995, or 110 | TLS, or STARTTLS |

The server is the mail hostname and the user name is the mailbox's address. **Download the Apple profile** sets up an iPhone, iPad or Mac in one step. JMAP, when it's on in the mail server's settings, answers at `https://` and the mail hostname at `/.well-known/jmap`. Mail apps get the edge's trusted certificate for the mail hostname; until it comes, the server uses one of its own, which apps warn about.

## Aliases, forwarders and catch-alls

An alias passes its mail on to mailboxes on this server; a forwarder sends it to addresses elsewhere, and one address can do both. Forwarded mail leaves with its sender rewritten (SRS), so it passes the receiving server's SPF checks, and bounces find their way back. Mail from other servers carries the rewritten sender here too, even when it claims a domain this server hosts: anyone can claim one, so mail passed on never passes SPF as one of this server's domains. Mail written here, by a mailbox or a site, keeps the sender it was checked against. The message trace shows senders as they wrote themselves. A domain's catch-all takes mail to any of its addresses nobody has.

## Automatic replies and filters

An **automatic reply**, such as an out-of-office message, answers each sender once a day, or as often as you choose up to once a month, between two dates if you give them. It never answers mailing lists, bounces or mail marked as bulk.

**Filters** sort a mailbox's incoming mail with rules: when the sender, the recipients, the subject, a header or the size matches, move or copy the message to a folder, redirect it, flag it, mark it read, discard it or refuse it. Filters run from the lowest order up, and a rule can stop the rest. Instead of rules, a filter can be a Sieve script of your own. Rules people keep in webmail run after the panel's filters, and the **Sieve scripts** tab shows every script the server has for the mailbox, those mail programs added over ManageSieve among them, and which one runs.

What automatic replies and filters send goes out for their mailbox: it counts toward the mailbox's sending limits, stops while the mailbox is suspended, and its From header can't name another account's domain, whatever a script asks. A redirect passes the message on as it came, with its sender rewritten and without this server's signature, since someone else wrote it. A refused message is bounced by Postfix with your reason, as mail to an address nobody has is. Sieve's notify extension isn't offered: scripts that use it are refused.

## Spam

Rspamd scores every incoming message. Above 6 it goes to the mailbox's Junk folder, above 15 it's held in quarantine, and above 30 it's refused before it's taken. The mail server's settings change these for the server, and each mailbox can have its own scores or turn filtering off. Greylisting, when it's on, asks unknown senders whose mail looks doubtful to try again a few minutes later, which most spam never does.

Allow and block lists take addresses or whole domains, as `@example.org`, for the server, for a domain or for one mailbox. Mail from an allowed sender is never spam. Mail from a sender the server blocks is refused before it's taken; mail from a sender a domain or a mailbox blocks is dropped without being delivered.

**Spam and quarantine** lists what the filter holds, for one mailbox or, for admins, the whole server. Read a message, then release it, delete it, or teach the filter: marking messages as spam deletes them, marking them as not spam releases them, and either way the filter learns from them.

## Sending

Mail goes straight to the recipients' servers unless a relay is set: a provider's submission server, for the whole server or for one domain, as when a cloud provider blocks port 25.

| Limit | Unless set |
|---|---|
| Messages one mailbox may send in an hour | 200 |
| Messages all of an account's mailboxes may send in an hour | 1,000 |
| Messages an account's sites and scripts may send in an hour | 200 |
| Recipients of one message | 100 |
| The largest message | 50 MB |

A domain's mail leaves from the address it names, or else from an address for mail the [network](../network/) module gives its account, or else from the server's own address for mail, and from its main address when there's none. Mail greets other servers with the reverse name of the address it leaves from, or else with the mail hostname. When the network module dedicates an address to an account's mail, or frees it again, the account's domains move to it, or back to the server's, right away: their SPF records name the address their mail leaves from now, and a mail hostname of its own leads to every address mail greets other servers with it from, so their reverse DNS leads back. An address dedicated to one account's mail is that account's alone: another account's domain can't name it, and one that named it before it was dedicated leaves from its own account's address or the server's instead, or from the server's main address when there's neither. Such a domain keeps naming the address, so it moves back once the address is free again, and its owners change its other settings as before; its page says where its mail leaves from now, and its SPF record and deliverability checks follow that address. Sites and scripts send with PHP's `mail()` or `sendmail`, or sign in to a mailbox on a submission port; port 25 takes mail for this server's domains alone and refuses mail from the server's own addresses, loopback, every address on its network interfaces and the public addresses the [network](../network/) module knows NAT maps to it, so nothing on it sends mail unseen. What a site sends with `mail()` or `sendmail` is known by the user who ran it: it carries its account's name in an `X-Racksail-Account` header and counts toward that account's limit, whether or not the account has mail domains, and it's refused when its envelope or its From header claims a domain of another account, or, while the mail hostname is the server's, an address there other than its own. While Postfix or the spam filter is restarting, such mail is refused for the site to try again rather than leaving without these checks, and what the server's own users send waits and goes out once the spam filter is back. A mailbox that signs in to send, on a submission port or over JMAP, is held to its own addresses and its limits, and its From header can't name a domain of another account either. Of the server's own users, `root` may send as anything; the others, which run no account's sites, can claim none of this server's domains but their own address at the mail hostname. Mail from other servers that claims the panel's own addresses is refused.

Outgoing mail is signed with DKIM as its From domain when whoever sent it may send as that domain: a mailbox, or a site, as its account's domains, and the panel and `root` as their sender's domain. Mail that came from elsewhere, and what filters redirect, is never signed here. Rspamd takes messages from Postfix alone, on a socket nothing else on the server reaches, so no site can have it check or sign a message of its own.

### From sites

A site's processes run in a sandbox that keeps them from gaining privileges, which Postfix's own `sendmail` needs to hand mail over, so sites send with Racksail's: the `sendmail` in every site's path, which PHP's `mail()` runs too, unless the site's own PHP settings name another `sendmail_path`. It takes the options of Postfix's that send mail, among them `-t`, `-i`, `-f`, `-F`, and `-bs` for an SMTP session on its input and output. It hands the message to Postfix while the site waits, and ends once Postfix took it or refused it. A message that wasn't sent makes `mail()` return false, and `sendmail` says why on its error output, which goes to the site's log, and ends with 75 when the message can be tried again later, as while Postfix restarts.

Software that runs `sendmail` by its name, or calls PHP's `mail()`, needs nothing more: WordPress, PHPMailer and Symfony Mailer's `native://default` send this way. Software that runs `/usr/sbin/sendmail`, as Laravel and Symfony Mailer's `sendmail://default` do unless told otherwise, fails at once, since that's Postfix's: tell it to run `sendmail -bs -i` instead, as `MAIL_SENDMAIL_PATH` in Laravel's environment, or `sendmail://default?command=sendmail%20-bs` for Symfony Mailer.

Accounts' shells send the same way, in the panel's terminal and over SSH: PHP's `mail()` runs Racksail's `sendmail`, a command run over SSH finds `sendmail` first on its path, and `racksail sendmail` works anywhere in the shell ([Files and terminal](../files/#shell-access-and-ssh)).

Without the mail module, or on another server of a [cluster](../cluster/), there's no mail server for sites to send through: `sendmail` sends nothing, says so and ends with 69, and `mail()` returns false. Sites there send over SMTP, signed in to a mailbox.

## Deliverability

**Deliverability** checks what decides whether a domain's mail lands in inboxes, against the world as it is now: whether its records are published, DKIM signing, SPF, DMARC and its alignment in the reports that came in, MTA-STS, TLS reports, the mail hostname, the reverse DNS of the address mail leaves from, which should give the name mail greets other servers with, whether port 25 is open, the Spamhaus, SpamCop and Barracuda blocklists, and the certificate. Each says what it found and what to do. A second SPF or DMARC record beside the domain's own fails its check, since receivers then apply neither. Where the panel can fix something itself, such as publishing missing records, signing with DKIM, quarantining what fails DMARC, publishing an MTA-STS policy or asking for TLS reports, a button makes the change, previewed first. Reverse DNS belongs to whoever gave you the address, so the check says what to ask them for.

## Reports

Domains ask receivers for DMARC reports and other servers for TLS reports, sent to `reports@` and the mail hostname. The mail service takes them in, zipped or not, and **DMARC and TLS reports** shows them by domain: who sent mail as the domain, from where, how much passed SPF and DKIM, and which servers couldn't send here over TLS. Reports are kept for 180 days unless the mail server's settings say otherwise.

## Queue and message trace

**Mail queue** lists the messages waiting to go out and why each waits. Retry them all now, or hold, release or delete those you choose. When many messages wait, or the filter holds some in quarantine, the panel's inbox says so for as long as it lasts. The events `mail.queue.backlog` and `mail.queue.cleared` say when many start and stop waiting.

**Message trace** answers "where did my email go?". Search by address, domain, queue ID or message ID over a time you choose, and each message shows every step the server's logs recorded: when it arrived and from where, what the spam filter made of it, and for each recipient whether it was delivered, waits to be tried again, bounced or was refused, with what the other server said. A domain's people see their own recipients of the mail sent to them, never the rest.

## Webmail

**Settings → Webmail** sets up Roundcube, from Debian's packages, as a site the module keeps. It answers at `webmail.` and each mail domain, and at `webmail.` and the mail hostname unless you choose another name, through the edge with its certificates. It takes the panel theme's colors unless you keep Roundcube's own, stops once nobody has used it for 15 minutes, and starts again with the next request.

**Open in webmail** on a mailbox signs in at once, with a token sent in a form rather than in an address browsers keep in their history. Sessions last 8 hours unless set, attachments may be up to 25 MB, and plugins such as managesieve, markasjunk, archive and zipdownload can be turned on and off.

## Moving mail in

An import copies mail into a mailbox from another server over IMAP, or from Maildir folders on this server, keeping folders, flags and dates. Running it again copies only what arrived since, so you can copy once, change the MX, and copy again. An account's own imports read Maildirs in its own directory; reading one anywhere else takes someone who may change the mail server. A copy over IMAP looks the other server up when it connects and refuses this server and addresses that aren't on the internet; a server on a private network, such as one beside this one, takes an admin's say-so.

Passwords can come along too: give a mailbox the hash from the old server, such as `{SHA512-CRYPT}$6$...`, and its owner signs in with the same password. Bcrypt, Argon2, the SHA-crypt family, MD5-crypt and the salted SHA schemes Dovecot writes all work; the next password set replaces the hash. Account archives carry mailboxes' hashes the same way, so moving an account to another Racksail server keeps its passwords.

## Backups, monitoring and the panel's own mail

[Backups](../backups/) of a mailbox dump its mail as a Maildir, which restores on any server, and webmail's contacts and settings are backed up too. The portable account archive carries mail domains, mailboxes with their mail and password hashes, aliases and automatic replies.

Monitoring watches Postfix, Cyrus, Rspamd, its Valkey and the mail service, and reports `racksail_mail_queue_messages` by queue, `racksail_mail_sent_last_hour`, and how many domains, mailboxes and aliases there are. Hosting usage counts each account's mail domains, mailboxes, aliases, the space its mail takes and the messages it sent in the last hour.

Once the mail server is set up, the panel sends its own notifications and customer emails through it, from `racksail@` and the mail hostname unless the mail server's settings name another address, whenever no [mail relay](../../notifications/#the-mail-relay) is set. **Send a test message** in the mail server's settings checks the way out, and the message trace finds it.

Add-ons can change Postfix's `main.cf` and `master.cf`, Cyrus's `imapd.conf` and `cyrus.conf`, and Rspamd's local settings through the `system.postfix.main`, `system.postfix.master`, `system.cyrus.config`, `system.cyrus.services` and `system.rspamd.config` hook points. What keeps mail safe stays as the module writes it: who may send as which address, who may relay mail through the server, that passwords only travel over TLS, where they're checked, how Cyrus sends its mailboxes' mail, and who Rspamd signs mail for. So does what Postfix and Cyrus run, since both start as root: settings that would have them run anything else, or as anyone else, such as Postfix's `daemon_directory` or Cyrus's `cyrus_user`, and services that run anything but their own programs, such as Postfix's `pipe` and `spawn`, are refused before anything is written, and Cyrus's services listen on the network or in the mail server's own spool. Nor can patches change where Postfix's local delivery writes or what it runs, or have Postfix use lookup tables whose libraries read settings of their own, such as `mysql:` and `ldap:`, or tables of files other than Postfix's own, in `/etc/postfix` and `/var/lib/postfix`, and `/etc/aliases`.

## From the API

```sh
api=https://panel.example.com:8443/api/v1
auth="Authorization: Bearer $RACKSAIL_TOKEN"
# a mail domain for an account, previewed
curl -H "$auth" -X POST "$api/mail/domains?dryRun=true" -d '{
  "scope": {"level": "account", "id": "acct_01jq3v8yxk2m5r7t9w1z4b6d8f"},
  "spec": {"name": "example.com", "dmarc": {"policy": "quarantine"}}
}'
# a mailbox, its password in the change's secrets
curl -H "$auth" -X POST "$api/mail/mailboxes?dryRun=true" -d '{
  "scope": {"level": "account", "id": "acct_01jq3v8yxk2m5r7t9w1z4b6d8f"},
  "spec": {"address": "jo@example.com", "name": "Jo Doe", "quotaMB": 2048},
  "secrets": {"password": "a long passphrase"}
}'
curl -H "$auth" "$api/mail/domains/mdom_01jq3w2c9d4f6h8k0m2p4r6t8v/deliverability"
curl -H "$auth" "$api/mail/trace?q=jo@example.com&since=2026-10-18T00:00:00Z"
curl -H "$auth" "$api/mail/queue"
```

Each change answers with its change set; with `dryRun=true` it's the preview, and the same call without it makes the change. Passwords, password hashes and relay passwords go in the change's `secrets`, so their values never appear in the spec or the audit log.
