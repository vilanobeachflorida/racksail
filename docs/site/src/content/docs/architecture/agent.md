---
title: "The agent"
description: "The privileged process that changes the machine through a fixed list of typed operations."
---

The agent is the only part of Racksail that runs as root. The panel never changes the machine itself: it asks the agent, and the agent only does what one of its operations does. One operation runs a command it is given: the assistant's optional shell tool, `ai.RunShell`, which the agent refuses unless root on the server has made `/var/lib/racksail-agent/allow-assistant-shell`, as the [security model](../../security/model/) explains. No other operation does.

## Operations

Every operation is a typed function with an input that validates every field before anything runs. Paths must be absolute, clean and inside the locations Racksail manages; names must match strict patterns; sizes are bounded. Each operation has a name, such as `WriteFile`, `EnsureUser`, `EnsureUnit`, `InstallPackages` or `ApplyFirewall`. Modules add their own, prefixed with the module, such as `dns.PublishZone`, and extend what file, unit and package operations may touch, such as allowing writes under `/etc/knot` for DNS. Those lists are fixed when the binary starts, and vendor package repositories are registered in the binary, so the panel can only name them. External programs always run with a fixed path and a list of arguments, never from a string put together at run time, and never through a shell but in two cases: the builder runs the build script it renders from its own tables and checked recipes, as an unprivileged user without network, and `ai.RunShell` runs the command an admin approved with `/bin/sh -c`, while root allows it.

The operations cover:

- users and groups, including picking free account IDs;
- files and directories, archives (tar, tar.gz, tar.zst and zip) packed and unpacked without following links out of the directory;
- systemd units, slices, sockets, timers and drop-ins, starting and stopping them, their status, resource limits and the journal;
- packages from Debian and pinned vendor repositories, held packages, upgrades, and vendor archives checked against a checksum or the vendor's signature before they are unpacked into a versioned directory under `/opt/racksail`;
- Btrfs subvolumes, quotas, snapshots and send streams, mounts, disks and their SMART health;
- the firewall, network configuration, sysctl, processes and certificates;
- kernel and network defaults, time synchronization, automatic security updates and scheduled reboots;
- credentials sealed with systemd-creds.

A few rules keep a panel that was taken over from taking the server:

- Paths are resolved one directory at a time below the location Racksail manages, never following a symbolic link on the way, so a link an account plants in its own directory can't send a read or a write the agent does as root anywhere else. Archives are packed and unpacked the same way.
- Unit files are read the way systemd reads them and may only use the sections and directives Racksail renders. Services run as an account or one of Racksail's own service users, never as root or the panel, and their commands can't use the prefixes that run them with full privileges; nothing but a service runs a command. An account's service keeps at least the sandbox every site gets. Racksail's own units are rendered by the agent itself, for a `racksail` executable only root can change, and only when the installer or the self-update code asks from the agent's own process; the agent's socket refuses the request. Drop-ins only tune resources, limits and restarts, and like resource limits they never reach Racksail's own units or the system services the agent renders, such as the firewall. The agent's own unit can't be disabled.
- Users and groups are only created and changed when they are Racksail's: accounts and `racksail-*` service users, never root or an administrator's login. What a user may be given follows from who it is on the machine: an account's home is its own directory, which the agent removes itself when the account goes, following no link in it, its subordinate IDs for rootless containers are its own range, and no account takes the name of a privileged group or of a user or group the system or its packages use, which a package installed later would adopt with the account in it.
- Only data disks are mounted: a disk named by its stable link under `/dev/disk`, never the system disk, a disk with RAID or LVM on it, or a filesystem already mounted somewhere else. They go at `/mnt/racksail/<name>` or over the accounts' area, where nothing can plant a symbolic link, always with `nosuid` and `nodev`. Mount units are held to the same.
- The server's container engines run as root and find a volume's directory by its path each time they start a container, so they never get that path. The agent opens the directory itself, one name at a time without following a link, and mounts what it opened in `/run/racksail-pins`, which only root enters, for the container to mount. It checks the path and pins it again before every start it makes and as it starts after a boot, before the engines do, so a link put in a directory's place later is never mounted.
- A snapshot is only restored from a file the agent saved itself and that hasn't changed since. Whatever arrives through `btrfs receive` is confined to its directory and loses set-user-ID and set-group-ID bits, device nodes, file capabilities and security labels, and a stream may only build on snapshots Racksail could read anyway.
- Snapshots of the system itself, such as the root filesystem before an upgrade, are kept where no operation reads, sends or copies them; they can only be deleted.
- Firewall rulesets may only define Racksail's own tables, so they can't touch another program's or read other files, and network files may only use what Racksail renders.
- Kernel parameters can only be the ones Racksail tunes, never those that weaken the kernel's own defenses.
- A container of the server's own engines that could take the server over, one that runs privileged, gets an engine's socket, a capability such as `SYS_ADMIN`, the server's input devices, such as the console's keyboard, its USB bus or its own serial ports, which carry a serial console, is made, and given a command to run, only once root on the server has made `/var/lib/racksail-agent/allow-privileged-containers`, which no operation writes. The panel's warnings about them are the panel's own.

Every operation can run in check mode, where it reports exactly what it would change, such as the packages and their download sizes, without changing anything. The panel's previews come from check mode. Operations are idempotent: running one again when the machine already matches changes nothing, so retries are always safe.

The whole list, with every input and output, is the agent protocol, published as `spec/agent-protocol.json`. Its version, which the agent's health check reports, says what a panel of another release can expect: the major version changes when a panel of an earlier one can no longer call an operation as it did, such as when an operation's input gains a field it must send, and the minor version when operations or optional fields are added. A cluster part way through an upgrade refuses such calls from servers not yet upgraded, and says so, until they are.

## The audit trail

The agent records every call: who asked, for which resource, what it touched, a hash of the input, how long it took and how it ended. Refused calls are recorded too, including callers whose certificate may not call the agent and peers refused during the TLS handshake, with the address they came from; a flood of refusals from one address is counted rather than recorded one by one. On a server the trail is in `/var/log/racksail-agent/audit.jsonl`, which only root can read and no operation can change, so a panel that was taken over can't erase what it did; the panel can read it back. Inputs that carry secrets aren't hashed.

## Drift

The agent remembers what it wrote for each resource. Every minute it checks the machine against that: files by their size and modification time, with a few read in full each time so edits that kept both are caught too, and units and drop-ins whole. When something it wrote is changed or removed by hand, or one of Racksail's services fails, it tells the panel once, and a panel that connects later hears about it then. The panel records it in the timeline and reconciles the resource it was written for, which puts things back within seconds instead of at the next resync.

## Network changes that undo themselves

A network change that could cut the server off is applied on probation. Unless the panel confirms it in time, which it can only do while it can still reach the server, the agent puts the previous configuration back on its own, even if it restarts in between. If putting the previous configuration back fails, the agent keeps trying. A confirmation that arrives after the deadline is refused as a conflict, so it is never mistaken for one that worked. A configuration that went back isn't put on probation again until the panel asks for it again or has moved on to another configuration since, so a panel that missed hearing it went back can't cut the server off a second time.

## Reaching other servers

On the panel's own server, the panel calls the agent over HTTP and JSON on the Unix socket `/run/racksail/agent.sock`, which only the `racksail` group can reach. Other servers are reached with mutual TLS, with certificates from a CA the panel keeps. A certificate says who holds it, the panel or the agent of a named server, and both sides check that rather than host names.

A server joins with `racksail agent join`, using a one-time token from the panel and the fingerprint of the panel's CA. Its agent then opens connections to the panel's hub and serves the panel over them, so the server needs no open management port, and it renews its certificate before it expires. A server removed from the cluster is cut off at once: its connections close, and it can neither connect again nor renew its certificate.

## The simulated server

Every operation works through the [system layer](../system-layer/), which has two implementations: `linux` for Debian 13, and `sim`, a simulated Debian 13 server held in memory. `racksail dev` and the tests use the simulated one, so every operation is tested without root. You can run a standalone agent against a simulated server, too:

```sh
racksail agent --sim
```

## Why it's built this way

A panel faces the internet and is among the most attacked kinds of software. Keeping the panel unprivileged and the agent small and strict means a compromised panel still can't run what it likes on the machine: it can only ask for operations that pass validation, and every change it makes went through the pipeline and the audit log.
