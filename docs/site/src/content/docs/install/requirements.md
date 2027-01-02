---
title: "Requirements"
description: "The hardware, network and Debian release Racksail needs."
---

## The machine

| | Minimum | Recommended |
|---|---|---|
| CPU | 1 core, amd64 or arm64 | 2 cores |
| Memory | 1 GB | 4 GB |
| Disk | 20 GB | 40 GB, or two disks for a mirror |

Racksail runs on Debian 13 (trixie) on amd64 or arm64, and nothing else. The ISO, from the [Download page](../download/), installs Debian 13 for you; to convert a server that already runs Debian, it must be Debian 13.

What the server needs beyond the minimum depends on what you run on it. The panel shows the expected memory and disk of every change before you apply it, including turning a module on. Some modules need hardware of their own: virtual machines need hardware virtualization (Intel VT-x or AMD-V, or KVM on arm64), and GPU or PCI passthrough needs an IOMMU. The panel explains what's missing when a module can't be turned on.

UEFI and BIOS machines both boot the ISO, and Secure Boot can stay on: the ISO boots Debian's signed bootloader and kernel. Hardware that needs non-free firmware, such as some network cards, storage controllers and Wi-Fi, needs the [firmware ISO](../iso/#the-firmware-iso).

### From a USB stick

A server can also [run from a USB stick](../usb-stick/) and keep every drive bay for data. It needs:

- a USB stick of 8 GB or more
- an amd64 processor
- 2 GB of memory; 4 GB are better, and 8 GB with virtual machines or ZFS
- a disk for the server's own data, best an SSD, which your files can be on too

## The network

The server needs to reach:

- a Debian mirror, `deb.debian.org` by default, to install Debian and its packages
- `github.com` and `api.github.com`, for Racksail's releases and the official catalog, and `release-assets.githubusercontent.com`, where GitHub serves their files from
- `tuf-repo-cdn.sigstore.dev`, for the Sigstore trusted root that releases' signatures are checked against
- the upstream sources of the software you choose to install, such as PHP or database packages; every download is shown, with its source, before it happens

A public IPv4 address, IPv6, or both work. Servers behind NAT, as on most clouds and home networks, work too; the setup wizard detects the public address.

## Ports

Racksail's firewall denies everything by default and opens a port only while something that needs it is active.

| Port | For | Open when |
|---|---|---|
| 22/tcp | SSH and SFTP | Always, on the port sshd listens on, so you can always reach the server |
| 8443/tcp | The panel, on the port [`panel.listen`](../settings/#panel) names | Always |
| 80/tcp, 443/tcp, 443/udp | Sites and whatever else the edge publishes at a name, such as an app or webmail, and meanwhile the panel under its hostname and at the server's addresses | Web hosting is active, or the edge publishes anything at a name, whichever modules are on |
| 62000 to 62999/tcp | Apps published [without a host name](../../modules/containers/#without-a-host-name) while the panel has no full one, each at a port of its own | Such an app is published, and then its port alone |
| 80/tcp, 443/tcp | Certificate authorities checking the names of a certificate a service uses, such as mail's | A service has such a certificate |
| 25, 465, 587/tcp | Mail from other servers, and mail clients sending | Mail is active |
| 143, 993, 4190/tcp | Mail clients reading over IMAP, and their filters over ManageSieve | Mail is active |
| 110, 995/tcp | Mail clients reading over POP3 | Mail is active and POP3 is turned on |
| 53/tcp, 53/udp | DNS | DNS is active |
| 445/tcp, 2049/tcp | SMB and NFS file shares, from the networks the shares allow | A share uses the protocol |
| 5353/udp, 3702/udp, 5357/tcp | Macs and Windows finding the server's SMB shares | SMB shares are announced |
| 8444/tcp, 8446/tcp | The cluster's hub, and virtual machines moving between servers | Another server joins the cluster, from its address |

Some ports are the ones you choose, and open only from where you allow: a WireGuard VPN's, a UPS shared with other machines (3493/tcp), the mesh network's relay (3478/udp), the ports of container apps and virtual machines you open, and a database server's port for its remote users.

If your provider has a firewall of its own, open 8443 there for the panel, and the others as you turn modules on. [A panel on the internet](../../security/public-panel/) says what to set up before people sign in from anywhere.

## A domain

You can start without one: the panel works on the server's address, every site gets a temporary address, and an app opens at a port of the server. To use your own domains, point them at the server, or let Racksail host their DNS.

Sending mail needs a hostname whose reverse DNS matches the server's address, and a provider that allows outgoing connections to port 25. The setup wizard checks both.
