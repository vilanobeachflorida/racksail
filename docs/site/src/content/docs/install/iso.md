---
title: "Install from the ISO"
description: "Boot the installer, answer five questions and get a ready server."
---

The Racksail ISO is a small network installer. It boots, asks five questions, installs Debian 13 from Debian's mirrors with Racksail on top, and reboots into a server whose panel is ready in your browser. It erases the disks you choose.

## Download

Every release has two images for each architecture on [GitHub Releases](https://github.com/vilanobeachflorida/racksail/releases), and the [Download page](../download/) links the newest release's:

| Image | For |
|---|---|
| `racksail-<version>-amd64.iso` | Most PCs, servers and virtual machines |
| `racksail-<version>-arm64.iso` | Arm servers and virtual machines with UEFI |
| `racksail-<version>-<arch>-firmware.iso` | The same, with Debian's non-free firmware added |

Each image is under 2 GiB. A server installed from a beta follows the beta channel, so it gets the betas after it, and stable releases once there are any; see [Which release](../download/#which-release).

### Check the download

Each release lists the SHA-256 checksum of every file in `SHA256SUMS`, and signs every file, the checksums included, with Sigstore. To check an image:

```sh
sha256sum --check --ignore-missing SHA256SUMS
```

To check the signature as well, with [cosign](https://docs.sigstore.dev/cosign/system_config/installation/):

```sh
cosign verify-blob \
  --bundle racksail-1.2.3-amd64.iso.sigstore.json \
  --certificate-identity https://github.com/vilanobeachflorida/racksail/.github/workflows/release.yml@refs/tags/v1.2.3 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  racksail-1.2.3-amd64.iso
```

A stable release or a beta is signed at its tag, as here. Nightly builds are signed by the release workflow running on `main`, so their identity ends in `@refs/heads/main`. [Check a download](../download/#check-a-download) checks every file at once, through the signature of `SHA256SUMS`.

## Write it to a USB stick

The image boots from a USB stick as it is. On Linux, with the stick at `/dev/sdX`:

```sh
sudo dd if=racksail-1.2.3-amd64.iso of=/dev/sdX bs=4M conv=fsync status=progress
```

On macOS, use the stick's raw device, such as `/dev/rdisk4`. On Windows, use a tool that writes images byte for byte, such as Rufus in DD mode. For a virtual machine, attach the ISO as a CD-ROM.

## Boot

Boot the machine from the stick. Secure Boot can stay on: the image boots Debian's signed shim, GRUB and kernel.

The boot menu offers:

| Entry | When |
|---|---|
| Install Racksail | The default, chosen after ten seconds |
| Install Racksail on the serial console | Headless servers reached through IPMI, a serial cable or a cloud console |
| Install Racksail with basic graphics | Screens that stay black with the first entry |
| Utilities | Check the medium for errors, open the firmware settings, boot from a disk, restart or shut down |

The installer has no memory test, and neither has the server it installs. To test the memory, before installing or once monitoring warns of [kernel errors](../../modules/monitoring/#kernel-errors), start the server from a Racksail stick, as [Test the memory](../../modules/monitoring/#test-the-memory) says.

The installer runs on the screen and on the serial console at the same time, so you can use whichever you can reach. Only one of them can install or rescue at a time: the other keeps its own screens, and installing there too says the installer is busy on another console. An [unattended install](../unattended/) shows its progress on both. The installed server keeps the consoles the installer was started with: its boot messages and a login prompt show on the serial console too, while its screen shows Racksail's status, and its boot menu shows on the serial port as well when the installer finds the port on the server, so a server without one shows no errors for it at boot. A server installed with basic graphics keeps them.

## Answer five questions

1. **Welcome**: **Install Racksail**, or one of the other ways in: **Restore a server from its backup**, **Rescue an installed server** (offered when the installer finds one) and **Install from a browser**. The language, the keyboard layout, restarting and shutting down are here too: the installer speaks the language you choose from then on, and the installed server keeps it.
2. **Network**: the port to use, then DHCP or a static IPv4 address with its gateway and DNS servers, a VLAN, and IPv6, automatic, static or off. DHCP is the default, and the screen shows the addresses it gave each port.
3. **Disks**: one disk, two disks as a mirror, or a custom layout with the Btrfs profile you choose (`single`, `raid1`, `raid1c3` or `raid10`). The installer shows what each disk holds now, and when it finds an earlier Racksail install it can reinstall the system and keep that install's data. Racksail uses Btrfs, with separate subvolumes for the system, logs, its state, your data and databases.
4. **Account**: the admin's login and password, with a strength meter, and their SSH keys, typed in or imported from a GitHub login. The password can stay empty when the admin signs in with keys alone. Also the server's name.
5. **Review**: everything you chose, and the disks that will be erased. Nothing is changed before you confirm.

The installer then installs Debian 13 from the first mirror that answers, moving on to the next one that answers when a mirror fails partway, sets up Racksail and its services, and installs the bootloader. When it's done, remove the USB stick and restart.

### When something fails

The installer says which step failed and why, and offers three ways on:

| Key | What it does |
|---|---|
| <kbd>r</kbd> or <kbd>Enter</kbd> | Tries the install again with the same answers |
| <kbd>e</kbd> | Saves the install's log as `racksail-install.log` on a USB stick: the one labelled `RACKSAIL` first, otherwise any FAT or exFAT stick |
| <kbd>Esc</kbd> | Goes back to change the answers |

A retry looks at the disks again and makes its plan afresh, so a disk that was plugged in or replaced meanwhile is taken into account.

## Restore a server from its backup

**Restore a server from its backup** installs a new server, then brings the old one back from its backups. Besides the usual questions, it asks where the backups are (S3-compatible storage, Backblaze B2, an SFTP server, a rest-server or a disk of this server), the credentials to reach them, the **backup key** you saved when you set up backups, and optionally which backup to restore; the newest is the default.

The restore itself starts once the new panel runs and its Backups module is on. The [setup wizard](../../getting-started/setup-wizard/) shows how far it got, or why it didn't start.

## Rescue an installed server

When a Racksail server doesn't boot, or nobody can sign in, boot it from the ISO and choose **Rescue an installed server**. The installer lists the installed systems it finds; choose one and it's mounted, with:

- **Open a shell in it**, inside the installed system; `exit` comes back to the menu
- **Give an admin a new password**, for any member of its sudo group
- **Repair its network**, with the same questions as the **Network** step
- **Unmount it and restart**, or **Unmount it and go back**

## After the reboot

The server's screen shows the [console](../console/): the panel's address with a QR code to open it on your phone, and the state of Racksail's services.

Open the address in a browser. The admin from the **Account** step is already the panel's first admin: sign in with their login and password, and the panel opens the [setup wizard](../../getting-started/setup-wizard/). The installer hands the panel the password's hash, never the password itself.

## Other ways to install

- [From a browser](../browser/), when you'd rather answer the questions from another computer.
- [Unattended](../unattended/), with the answers in a file, for many servers or for automation.
- [On a USB stick](../usb-stick/) that the server runs from, when every drive bay is for data.

## The firmware ISO

Debian keeps firmware that isn't free software out of its main archive. Most servers and virtual machines don't need it, but some network cards, storage controllers, Wi-Fi adapters and graphics cards do. The firmware ISO adds every firmware package from Debian's `non-free-firmware` area to the installer, including CPU microcode updates.

Its file name ends in `-firmware.iso`, and its boot menu says "with non-free firmware". The installer adds the firmware the machine's hardware needs to the server it installs, so the hardware keeps working after the reboot. Use it if the standard image doesn't find your network card or disks. Firmware is the only thing it adds: Racksail installs nothing else that isn't free software by default.
