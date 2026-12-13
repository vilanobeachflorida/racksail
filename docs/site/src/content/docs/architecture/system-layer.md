---
title: "The system layer"
description: "How the agent touches the machine, the simulated server, and the defaults Racksail applies."
---

The agent's operations reach the machine through the system layer: one interface per area, such as users, files, systemd, packages, Btrfs, disks, the firewall, the network and the journal. There are two implementations of every interface.

## Linux

The Linux implementation drives Debian 13. It talks to systemd over D-Bus, reads the kernel's view of disks, network interfaces, CPUs, Secure Boot and the TPM, and reads SMART data from `smartctl`. A disk counts as the system's when the root filesystem or the boot partition is on it, even through RAID, LVM or encryption, and a disk with any of those built on it counts as in use. External programs are run with a fixed path and a list of arguments, never through a shell but for the builder's build script and the assistant's optional shell tool, which [the agent](../agent/) describes.

Where accounts can change files, the agent works through views of a directory that open every path one directory at a time, refusing any symbolic link on the way, even one swapped in while the agent works. The directories trees open for archives work the same way. What the agent reads for an account's user goes through such a view reading as that user, which decides on each directory and file as it opened it whether the user could have read it, so nothing the account renames into place after a check is read for it.

## The simulated server

The simulated server implements the same interfaces without touching anything: a Debian 13 server with disks, network interfaces, CPUs, packages, services, logs and metrics, all in memory. Every operation changes it the way it would change a real server. `racksail dev` keeps one between runs, with the timings of a small real server, so the whole product works on a laptop without root.

## Rendering

Every file Racksail writes, such as systemd units, network and firewall configuration, apt sources and kernel settings, is produced by a pure function and checked against a golden copy in the tests. What a change will write can be shown before anything is written.

Unit files go the other way too: a parser reads them exactly as systemd does, with its comments, continued lines and trimming, and a checker holds each type of unit to the directives the renderers use, with their values. The units the renderers produce for accounts pass it; a unit that would run a command as root, hand a service another account's directories, leave out part of an account's sandbox or stop the machine doesn't. Drop-ins are held to the sections of their unit's type and to resources, limits, restarts and dependencies. Network files and firewall rulesets are checked the same way: only what Racksail renders, and only Racksail's own tables.

To tell whether a resource limit is already in place, the agent reads a unit's configuration the way systemd loads it: the unit file of the highest priority only, then its drop-ins in the order of their names, whichever directory they're in, with those of its template, its name's dash prefixes, its aliases and its type, and the ones `systemctl set-property` keeps under `system.control`. A limit counts as kept only when that is what applies after the next reboot, so a drop-in that overrides it is never mistaken for one that doesn't.

Sandboxes don't deny any addresses by default, because denying the server's own addresses would also cut a site off from its database on the same server. Nothing privileged is reached by address instead: the agent's socket, the edge's admin socket and the panel's edge-facing socket are Unix sockets under `/run/racksail` that the sandbox hides, and although a site can still reach the panel's own port over loopback, the panel authenticates every request and believes a forwarded client address only on the socket the edge proxies through — never from a loopback peer — so a site can't forge the address the panel's allowlist and rate limits key on. A module that keeps the panel on a management address of its own denies that address.

## Platform units

Racksail runs as three services in `racksail.slice`, with every account's workloads in its own slice inside `racksail-accounts.slice`:

- the agent, as root, the only process that changes the machine;
- the panel, as `racksail`, with a read-only view of the system and no capabilities;
- the edge, as `racksail-edge`, allowed to listen on ports 80 and 443 and nothing more.

Sockets systemd holds connect them: `racksail-edge.socket`, the edge's admin socket, which starts the edge when the panel first sends it routes, and `racksail-panel.socket`, through which the edge reaches the panel and which starts the panel when a request arrives. Add-ons call the panel through a third, `racksail-addons.socket`, which starts it the same way. The agent renders all of these itself, and only the installer and the self-update code, running in the agent's own process, can have it write them; a panel can't rewrite them, adjust their limits or keep the agent from starting at boot.

`racksail-accounts.slice` sits inside `racksail.slice`, as its name says to systemd, so the platform and the accounts together share the machine evenly with the system's own services, such as SSH and the journal. Inside, the agent, the panel and the edge each outweigh all the accounts together for CPU and I/O, so they stay responsive when a site is busy, and the memory they need is protected from the accounts. The agent shares the host's mounts, so a data disk it mounts is there for every service. The unit files ship in `packaging/systemd`.

## Defaults

Racksail tunes the kernel when it installs, whether from its image, by converting a server or from its Debian package: BBR congestion control with the fq scheduler, larger connection queues and buffers, a connection tracking table sized to the memory, hardened routing settings, and compressed swap in memory with zram. Only the parameters on Racksail's list can be changed, so nothing can turn off the kernel's own protections. The clock is set to UTC and kept synchronized by systemd-timesyncd, Debian's security updates install automatically, and a reboot a kernel update needs can be scheduled for a maintenance window. Full upgrades take Btrfs snapshots of the system first.
