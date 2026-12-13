---
title: "Virtual machines"
description: "Virtual machines, system containers, the ISO library, templates, passthrough, consoles and snapshots."
---

The Virtual machines module runs virtual machines and system containers with [Incus](https://linuxcontainers.org/incus/). A virtual machine has its own kernel and firmware, so it runs Windows, other Linux distributions or anything else that boots on a PC. A system container is a whole Linux system that shares the server's kernel: lighter and quicker to start, for Linux only. Find them under **Virtual machines** in the panel.

Nothing is installed when you turn the module on. Incus and QEMU are installed the first time you make a machine, the UEFI firmware with them, swtpm with the first machine that has a TPM, and distrobuilder the first time Windows media gets its drivers.

## What the server needs

Virtual machines need hardware virtualization, Intel VT-x or AMD-V, switched on in the firmware. Passing a PCI device or a graphics card through also needs the IOMMU: VT-d or AMD-Vi in the firmware, and `intel_iommu=on` or `amd_iommu=on` on the kernel's command line. System containers need none of it.

**Virtual machines → Hardware** shows what the server can do, with what to change when something is missing: whether KVM works, whether the IOMMU is on, how many huge pages the kernel keeps, and every PCI device by IOMMU group, with the machine each one is passed through to.

## Making a machine

**New machine** walks through it:

1. **Start from** a template, a copy of another machine, an import from another hypervisor, or a backup file of a virtual machine or system container, Racksail's or another Incus server's.
2. **Hardware**: its name, whether it is the server's or an account's, CPUs, memory, disks, firmware, installation media and network cards, whether it starts now and with the server, and under **Advanced** what needs care: pinned CPUs, huge pages, live migration, containers inside a system container and the storage pool its disks are on.
3. **Set up**: for a cloud image, the user, SSH keys, packages and time zone cloud-init sets up on first boot. **Add my SSH key** adds the SSH keys you keep under **Settings**.
4. **Review** what the machine will be, then the change before it is made, as every change in Racksail is. The preview says what is installed and downloaded: Incus and QEMU the first time, and the image with its size unless the server has it already.

Anything the panel refuses takes you back to the step with the setting it is about.

The templates Racksail comes with are Debian 13 and 12, Ubuntu 24.04 and 26.04, AlmaLinux 10, Rocky Linux 10 and Alpine as cloud images, Windows 11 and Windows Server 2025 from your installation media, an empty machine that boots from an ISO image, and Debian and Ubuntu system containers, one of them ready to run Docker inside. Cloud images come from [images.linuxcontainers.org](https://images.linuxcontainers.org/), which Incus checks against the image server's checksums; each is downloaded once and kept for the next machine. Save a machine's settings as a template of your own with **Save as a template** in its **More actions** menu, or when you review a new machine; **Virtual machines → Templates** lists them, and the wizard offers them after the popular templates.

A machine's name is its host name: lowercase letters, digits and single dashes. Names are the server's or each account's own, so two accounts can each have a machine called `web`; the server's machines have their names in Incus too, and an account's have the account's mark added, such as `web--3f9a0c12e4b7`.

A machine is the server's own or an account's. An account's machine runs beside other people's, so the server's PCI and USB devices, pinned CPUs, huge pages and storage pools go to the server's own machines only.

Change a machine later on its **Settings** tab, which has every setting, or on its **Devices** tab for passthrough and CD drives. Each change is previewed before it is made.

## Hardware

- **CPUs**: a number of CPUs, which a running Linux machine takes more of without restarting, or the server's CPUs to pin it to, such as `2-3,6-7`, which takes a restart.
- **Memory**, in MiB. **Huge pages** back a virtual machine's memory with 2 MiB pages the kernel sets aside for it, which large or busy machines run faster on; Racksail keeps as many as the machines that use them need, and refuses more than the server can spare.
- **Disks**: the root disk and up to fifteen more, each with its size in GiB and how the machine sees it: virtio-scsi, virtio-blk or NVMe. Disks grow but don't shrink. With the [Storage](../storage/) module, a machine's disks can be on one of its pools, copy-on-write off.
- **Network cards**, each one of three kinds:
  - **LAN**: on the network beside the server, through a bridge of its interface, with its own address from your router. A VLAN tag is optional.
  - **NAT**: a private address behind the server's. Give it a fixed address to forward the server's ports to it, such as port 2222 to the machine's SSH.
  - **Isolated**: reaches only the other machines on the isolated network.

  The [Network](../network/) module makes the bridges. A card keeps the MAC address it is given, or one that stays the same for the machine and card, so the guest keeps its leases after a restore or a move. A fixed address has to be in the bridge's network, outside the addresses its DHCP server hands out, and not another machine's: on a `/24`, from `.2` to `.127`, since the DHCP server hands out `.128` to `.254` and a machine that leased the address would share it.

  On a server set up with an earlier build, whose bridges handed out leases from `.10` on, a card may have a fixed address from `.128` to `.254`. The machine keeps it, but its next change is refused, naming the address and the range the DHCP server hands out, until that change also gives the card an address in the lower half. A guest that leased an address from `.10` to `.127` gets one from the upper half when it renews its lease; give it a fixed address if others reach it by that address.

  A forward takes a port nothing else has: not one the server serves itself, such as SSH's, the websites', the panel's or a module's, and not one another machine forwards.

  An account's machines together stay within the memory and CPUs the account's limits give it, and are never promised more disk than the server has to spare: what each of them may still write, its disks' sizes less what they hold, fits in what the server's filesystem has left, so making or growing a disk beyond that is refused. With the [Hosting](../hosting/) module, plans limit an account's machines, their disks and its ISO images too. An account's machine reaches the network through NAT, on a network of the account's own that none of the server's machines or other accounts' are on, so no other tenant shares its addresses. Each of its cards has a fixed address on that network, never one its DHCP server hands out: the one you give, or the next free one when you leave it empty, which the preview shows and the machine keeps. The card sends only from its own MAC and that address, sends no IPv6, and reaches the account's other machines only through the server, and the machine forwards ports only on an address dedicated to its account; once the account no longer has that address, the forwards on it go. A machine made from a cloud image gets its address through cloud-init. One installed from an ISO, such as Windows, has no network until you set the same address inside the guest, with the network's first address as its gateway and DNS server: for 10.64.3.2/24, the gateway is 10.64.3.1. A fixed address can't be the network's own, its gateway or its broadcast address. An account's machines get network cards only from a Network module that keeps such networks apart.
- **Firmware**: UEFI, with Secure Boot on or off, or BIOS for systems that can't boot with UEFI, and a virtual TPM 2.0.

Changes that a running virtual machine only takes when it boots, such as its firmware, pinned CPUs, a TPM or a passed-through device, restart it, and the preview says so first.

## The ISO library

**Virtual machines → ISO images** keeps the images machines install from:

- **Download by URL** over https. The image is checked against its SHA-256 or SHA-512, which you paste, or which is read from the list of checksums published beside it, such as Debian's `SHA256SUMS`. An image that doesn't match is thrown away. The preview says how big the download is when the server it comes from says. The image is checked once: after that Racksail only makes sure it is still the file it checked, so a list of checksums that has moved on to a newer release, or a server without internet, doesn't matter. An account's images come only from addresses on the public internet, never from the server's own network.
- **Upload** from your computer. The browser sends the file in pieces of 8 MiB, so an upload that was cut off carries on where it stopped, and the server puts them together and checks the SHA-256 once every piece is there. Pieces of an upload nobody finished are removed after a day.

Put an image in a machine's CD drive, and mark it to boot from it while you install. An image can't be deleted while a machine has it in a CD drive.

Images, uploads and machines' disks share a filesystem with the server, which always keeps a twentieth of it free, and at least 1 GiB. A download that is larger than what is left is refused before it starts, as soon as the server it comes from says how big it is, and stopped when it turns out larger. An upload needs room for twice its size, beside what the other uploads still have to send, since its pieces stay until the file made of them is checked. An account has at most three uploads and two downloads under way at a time.

### Windows

Windows Setup doesn't see the virtual disk or network card without the virtio drivers. Add the virtio drivers to the library (**Add the virtio drivers** on the ISO images screen fills in their download), then add your Windows installation media with the drivers set: Racksail puts the drivers into a copy of the media with distrobuilder, so Setup finds the disk on its own. The Windows 11 template gives the machine UEFI with Secure Boot and a TPM, which Windows 11 needs, and the drivers' image in a second CD drive for the network card and the guest tools.

### Cloud-init

Machines made from cloud images are set up by cloud-init on first boot: their host name, a user who may use sudo with your SSH keys, packages to install and the time zone. Paste more cloud-config to have it merged in after Racksail's: its lists are added to Racksail's and its other settings replace them. A NAT or isolated card with a fixed address gets it through cloud-init too, found by its MAC address and given the card's name.

## Passthrough

Pass a PCI device to a virtual machine from its **Devices** tab: a graphics card, a network card, a controller with its disks. Devices the IOMMU can't keep apart are in the same group and go to the machine together, such as a graphics card and its audio function; the Hardware screen shows each group. Racksail refuses, and says why, a device the server's console is on, one in a group with others that weren't passed through with it, and one another machine has. It also refuses the controller of a disk the server uses, mounted, as swap, or in an array, volume group or Btrfs filesystem, and a network card that is up or part of a bridge or bond, since passing either through would take it away from the running server. A free controller or network card goes to the machine with everything plugged into it. The server's agent holds to this itself, and to bridges and the motherboard's own parts staying with the server, whenever a machine is made, changed or moved to the server, so it doesn't rest on the panel alone.

A graphics card goes to a virtual machine whole. A system container gets the card's render and display devices instead, so several containers can share one card for transcoding.

USB devices are passed through by their vendor and product IDs, with the serial number to pick one of several alike, so a Zigbee or Z-Wave stick follows the machine whichever port it is in.

## Consoles

The **Console** tab opens the machine's console in the browser: the screen of a virtual machine, with its keyboard and mouse, or the serial console of a virtual machine or a system container, in a terminal. Click the screen to type into it; **Send Ctrl+Alt+Del** and **Full screen** are beside it. Using a console takes the permission to use machines' consoles, and opening one is recorded in the audit log. A console nobody types in or reads for an hour closes, and so does one whose sign-in stops working, as when you sign out, your session ends or what you may do changes.

## Snapshots, clones and backups

- **Snapshots** keep a machine's disks as they are, every one of them, and the memory of a running virtual machine too when live migration is on for it. Take one before an upgrade, or on a schedule (hourly, daily, weekly, monthly or a cron schedule) that deletes them after the days you choose. **Restore** puts the machine back as a snapshot has it.
- **Clone** makes a new machine as a copy of another, as it is now or as one of its snapshots has it.
- **Backups**: the [Backups](../backups/) module backs up machines as Incus writes them, with every disk, while they run, and restores them over what they became. A virtual machine goes into an account's portable archive with its disks as raw images, copied from a snapshot while it keeps running, which import on another Racksail server. A system container goes into it as an item of its own with its backup, and comes back from it as a stopped container, its backup kept in the account's imports directory. A card an imported machine can't have as it was goes behind NAT, keeping its name and MAC address, and the import says so: a card on the local network while Racksail configures no interface of the server's to bridge, and every card of an account's machine that isn't NAT already.

A machine made from a backup keeps only what Racksail gives machines itself, since a backup can come from anywhere: privileged mode, raw settings, the server's directories and devices, PCI devices and graphics cards the server needs, profiles and the backup's snapshots are left out, and the change says which. A backup without a root disk, or of a container that would run as the server's root user, is refused.

## Starting with the server

Machines set to start with the server start in their order, lowest first, each after the delay you set after the one before, and stop in the opposite order when the server shuts down. Machines that don't start with the server stay stopped after it restarts, even those that ran before, until you start them; their page says why. One that should start with the server and still hasn't ten minutes after it restarted, as when its network wasn't up yet, is started then. A machine that stops by itself while the server runs is started again, and the inbox says so. Turning the module off stops every machine and keeps them, then stops Incus, which no longer starts with the server, so none starts by itself; turning it on again starts Incus and those that should run.

## Moving machines between servers

With the [Multi-server](../cluster/) module, **Move to another server** moves a machine to another server of the cluster with its disks. It lists the cluster's servers, whether each answers, and why the machine can't move to one or moves there stopped. A virtual machine with live migration on moves while it runs, between servers with the same processor; anything else stops, moves and starts again there. A machine whose disks are on a storage pool, which has disks besides its root disk, ISO images in its CD drives or devices of its server passed through stays where it is until those are taken out, and the move says which; so does one the other server has no room for, its pinned CPUs, memory or huge pages. The ISO library is kept on the panel's own server, and the [Network](../network/) module makes the bridges of network cards there alone, so a machine with network cards moves only to the panel's own server, and a new machine with ISO images or network cards goes there, whichever servers have the vms role. While a machine moves, the receiving server reaches the sending server's Incus on port 8446, which Incus listens on only until the move is done; the Multi-server module keeps that port open between the cluster's servers only, never to everyone.

## Importing from Unraid and libvirt

**Import** turns another hypervisor's VM into a machine of Racksail. Paste the VM's libvirt definition, which Unraid shows in the VM's XML view, and say where the source's directories are on this server, such as Unraid's `/mnt/user` where its adopted array is mounted. Racksail reads the definition into a machine you can change before it is made: its CPUs and their pinning, memory, firmware with Secure Boot and the TPM, network cards with their MAC addresses, passed-through devices and its disk images, with their sizes as the server reads them. It lists what doesn't carry over, such as the images in its CD drives or a whole disk of the source server passed to it, which you copy to an image first. A card on libvirt's default network, which Unraid names by its bridge, `virbr0`, stays behind NAT here; one on another of libvirt's networks is isolated, and one on a bridge of the source server's own, such as `br0`, is on the local network.

The disk images, raw, qcow2, VMDK, VDI or VHDX, are converted into the machine's disks with qemu-img when it is made. Images that name other files, such as a backing file, are refused. An admin imports from the data disks and from `/srv/racksail/vms/imports`; an account imports only from its own directory there, `/srv/racksail/vms/imports/<account id>`. A backup or a disk image on your computer goes there with **Or upload it from your computer** on the backup tab of a new machine, in pieces of 8 MiB like ISO images, so choosing the same file again after an upload was cut off carries on where it stopped.

## From the command line

Everything on these screens is in the CLI too:

```sh
racksail vms machine list
racksail vms machine create --file web1.yaml --dry-run
racksail vms machine snapshot vm_01j9… --name before-upgrade
racksail vms machine stop vm_01j9…
racksail vms machine host
racksail vms iso create --file debian.yaml
```

A machine's settings, as `web1.yaml`:

```yaml
scope: {level: server}
spec:
  name: web1
  type: vm
  os: linux
  source: {type: image, image: debian/13/cloud}
  cpus: 2
  memoryMB: 2048
  disks: [{name: root, sizeGB: 20}]
  networks: [{name: eth0, mode: nat}]
  cloudInit:
    user: ana
    sshKeys: ["ssh-ed25519 AAAA… ana@laptop"]
  state: running
```
