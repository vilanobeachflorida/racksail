# Security

Racksail runs as root on machines connected to the internet and is trusted with other people's websites, email and files. Control panels are among the most attacked software there is. These rules aren't optional.

## Threat model

| Threat | Main defenses |
|---|---|
| A customer attacks another customer on the same server | Linux users per account, sandboxed systemd services, per-account slices and quotas, rootless containers, private /tmp, socket binding limits, per-account outbound IP |
| The internet attacks the panel | Small attack surface, authentication on everything, rate limits, lockouts, passkeys and TOTP, step-up confirmation for sensitive actions, CSRF protection, strict Content Security Policy, secure cookies, optional IP allowlists, fail2ban-style bans in nftables |
| A compromised site tries to take the server | The site runs as its account user in a sandbox with no access to other accounts, the panel or the agent socket |
| A compromised panel tries to take the server | The panel runs unprivileged; the agent accepts only typed, validated operations from a fixed allowlist |
| A malicious or careless add-on, recipe or theme | Declared permissions enforced at runtime, sandboxed processes, no network unless declared, preview and audit of every change, safe mode, signed catalogs, no code in themes, no custom CSS from catalogs |
| Prompt injection through logs, emails, files or DNS records reaching the assistant | Untrusted content marked as data; the assistant has the user's permissions only; every change goes through preview and approval; no free-form command, HTTP or email tools; secrets never reach the model |
| Supply chain | Pinned upstream sources, signature and checksum verification, a delay before new upstream releases reach the catalog, signed Racksail releases with SBOMs, dependency scanning, license allowlist |
| Someone at the console | The console menu requires the admin password for anything beyond showing status; safe mode and password reset are logged |

## Rules for code

1. The agent exposes only typed operations. Each validates every argument (paths stay inside allowed roots, names match strict patterns, sizes are bounded), and every call, refused ones included, is recorded in the agent's audit trail. Other servers' agents are reached only with mutual TLS, with certificates that name who holds them.
2. No shell. External programs run with argument vectors only. The one exception is the builder's build script: a build root runs the `/bin/sh` script `builder.Build` writes there, as compiling software takes. The script is rendered in Go from the builder's compiled-in tables and validated recipes alone (names, versions and options the tables list, and ini values the recipe check limits to plain characters, written into a quoted here-document), never from text a request passes through, and it runs as the unprivileged build user without network, privileges or capabilities, chrooted into the build root, or for a runtime whose own build is only unpacked, as Node.js, with nothing but an empty `/build` and its sources added to a read-only system. The other exception is the assistant's optional shell tool: `ai.RunShell` runs one command with `/bin/sh -c` as root, which is what the tool is for, and only when all of these hold: the assistant's settings turn the tool on, root on the server made `allow-assistant-shell` in the agent's own state directory, which no operation writes, so a panel that was broken into can't allow itself a shell; the person is one of the server's admins; and they approve that one command in a panel session after confirming it's them recently. Each command stops after two minutes. The agent's audit trail records each call without its input, as it does every operation's, so the panel's audit log keeps the command itself: who approved it, whether it ran, was refused or failed, its exit code and what it printed, with secrets redacted and each stream cut at 8 KiB. Decision L5 holds this exception for the maintainers' approval, as it does the builder's.
3. Every API operation checks permissions through the central authorizer. A test enumerates every operation and fails if one isn't covered.
4. Every mutation goes through the change pipeline, so it is validated, hooked, previewed (when interactive) and audited.
5. What a module makes on the server for an account's or a reseller's resource, such as an app's firewall openings, a site's dedicated address or a VM's bridge, stands without grants on the server only as made for that resource (decision D8): the kind must say whom its resources are for, a module's hook must have added the change, or an undo put back what one had added, the person must change the resource itself in the same change set with their own grants, and validation, the validate hooks and plans' limits still apply. The module that keeps the kind refuses what would reach another owner's addresses, ports or bridges, or the server's own, and releases what was made when its owner goes.
6. Secrets are encrypted at rest, redacted in logs, API responses and assistant context, and only decrypted where they're used.
7. Uploaded and imported files are size-limited, checked for path traversal, and parsed by fuzzed parsers.
8. Templates (emails, error pages, generated configs) escape by default.
9. Sessions: HTTP-only, Secure, SameSite=Strict cookies; rotation on login and privilege change; idle and absolute timeouts.
10. Rate limits and lockouts on every authentication endpoint, including SFTP, SSH and mail authentication (through nftables bans). The shares' WebDAV server answers a share user whom a share doesn't let in with 403 rather than 401 (`AuthzSendForbiddenOnFailure`), so clients don't ask for the password again and the edge counts only wrong passwords and users toward an address's ban. A 403 tells whoever guessed that the password was right. That is accepted because every wrong guess before it counted toward the share user's lockout and the address's ban, so guessing gets no more tries, while a device with a saved password isn't banned for asking where it may not go.
11. Default-deny firewall. Each module opens only the ports it needs, and only while it's active.
12. New dependencies are reviewed for license and maintenance.

## Sandboxing

Site and worker services run with at least:

`User=` the account user, `ProtectSystem=strict`, `ProtectHome=tmpfs` with the account's own directory bound in, `PrivateTmp=yes`, `PrivateDevices=yes`, `NoNewPrivileges=yes`, `ProtectKernelTunables=yes`, `ProtectKernelModules=yes`, `ProtectControlGroups=yes`, `RestrictSUIDSGID=yes`, `RestrictNamespaces=yes`, `LockPersonality=yes`, `MemoryDenyWriteExecute=yes` where the runtime allows it, `SystemCallFilter=@system-service`, and `SocketBindAllow=` for the site's own socket or port.

The agent's socket, the edge's admin socket and the panel's edge-facing socket are Unix sockets under `/run/racksail`, which `InaccessiblePaths=-/run/racksail` hides from the sandbox, so reaching them doesn't depend on an address rule. The sandbox denies no addresses by default, because denying the server's own addresses would cut a site off from its database on the same server, which systemd can't tell apart by port. That works only because none of those privileged channels is reached by address: the panel's own port (8443) authenticates every request and, crucially, trusts a forwarded client address only on the `/run/racksail` socket the edge proxies through, never from a loopback peer, so a site reaching the port over loopback can't forge the address the allowlist, the rate limiter and the lockouts key on. A module that keeps the panel on a management address of its own denies that address with `IPAddressDeny=`. The rendered profile is `system.Sandbox` in `internal/system`, and the system layer page in the documentation site explains the reasoning.

End-of-life runtimes (for example PHP 5.x and 7.x) always get the strictest profile, the web application firewall in blocking mode, and a permanent warning badge.

## The assistant

- It acts with the signed-in user's permissions, through the same API.
- Every change it proposes is a change set the user reviews and applies. Permission modes: ask every time (default), auto-approve reversible changes, read-only.
- Tool results from logs, files, emails, DNS records and other outside sources are marked as untrusted data in the model context, and so is what a person asks about from where it shows, such as log lines, inbox items and errors, which the panel sends beside their question rather than in it.
- It has no tool that runs arbitrary commands, sends arbitrary HTTP requests or sends email, none that changes where the panel sends its notifications, mail, webhooks or billing notices, such as people's own addresses and customers' contacts, and none whose changes its arguments don't show: submitting, applying and undoing change sets, importing account archives and retrying jobs are left to people in the panel, so a preview stays a preview. Changes that route mail to addresses they name, such as forwarding aliases and DNS records, changes that have the server send data to, fetch from or connect to an address or host they name, such as a backup destination or a monitoring check, changes that bring back settings from a backup, an earlier version or what a migration copied, changes to add-ons' kinds, whose fields aren't known in advance, and changes to the rules and settings other changes follow, policies, modules' settings, the mail hostname every domain's MX names and the records new zones get, always need approval, whatever the permission mode, and the MCP server only previews them. A change the assistant or an MCP app makes without approval is also judged by its change set as planned, before anything is written, since composite operations such as installing a catalog item make changes of other kinds, and policies fill in fields: one that holds a change of those kinds, or of where the panel sends things, is previewed instead. What hooks add for the changes asked for, such as a new site's records, isn't judged that way: hooks follow the change and the settings above, which is why those settings need approval themselves. Tests read every field of the API, and every operation that applies, undoes, submits, imports, restores or rolls back, and fail on one that isn't accounted for. If an admin enables the optional shell tool, every command needs individual approval (rule 2).
- Secrets are replaced with placeholders before anything reaches a model.
- Admins choose which providers each account may use and can require local models only.

## Reporting vulnerabilities

See [SECURITY.md](../../SECURITY.md).
