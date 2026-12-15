---
title: "Unattended installs"
description: "Install without questions from an answers file."
---

An answers file answers the installer's questions ahead of time, so a server installs without anyone at the screen. It's how you install many servers alike, and how Racksail's own tests install it every night.

## Give the installer the file

The installer looks for answers in two places when it starts:

- **A USB stick**, a CD, or any volume, labelled `RACKSAIL` with the file `answers.yaml` at its root. FAT and ISO 9660 both work.
- **A URL** on the kernel command line: `racksail.answers=https://deploy.example.com/web1.yaml`. To add it, press <kbd>e</kbd> on the boot menu's first entry and append it to the line that starts with `linux`, or set it in your network boot configuration.

A USB stick can take a few seconds to show up after the machine starts, so for the first 20 seconds after boot the installer keeps looking for one, and keeps trying to read one it found, before it shows its questions or why it can't read the stick. The network can take a while too, so the installer tries the URL for two minutes, and says on the screen why it tries again: the network may still be coming up, or a server answered with an error, such as a file it doesn't have or a certificate the installer doesn't trust.

When it finds answers, it checks them before touching anything, says on the screen and the serial console which disks it installs on and what that erases, and installs without asking. Both show the install's progress, whichever of them installs, but only that one takes keys, such as <kbd>Enter</kbd> to try a failed step again; the other one says which console that is. A file that doesn't pass the checks stops the install with the reason, before any disk is changed, and so do answers the installer can't get: a stick labelled `RACKSAIL` without `answers.yaml`, a URL that isn't `https`, or one that still fails after the two minutes. The reason stays on the screen until you press <kbd>Enter</kbd>, and the installer then looks for the answers again, so you can fix the file on the stick or the server in the meantime.

When a step of the install fails, the installer explains what happened, writes its log as `racksail-install.log` to a FAT or exFAT USB stick if one is plugged in, and tries again when you press <kbd>Enter</kbd>.

When it finds no answers, the installer says so before it asks its questions, on the screen and the serial console alike: "No answers file was found, so the installer asks its questions on this console."

To make the USB stick on Linux:

```sh
sudo mkfs.vfat -n RACKSAIL /dev/sdX1
sudo mount /dev/sdX1 /mnt
sudo cp answers.yaml /mnt/answers.yaml
sudo umount /mnt
```

A virtual machine can take its answers as a second CD image, beside the installer's. To make the image on Linux:

```sh
genisoimage -V RACKSAIL -r -o answers.iso answers.yaml
```

## The file

Answers files are YAML. The schema is [spec/schemas/answers.schema.json](https://github.com/vilanobeachflorida/racksail/blob/main/spec/schemas/answers.schema.json).

```yaml
format: 1
mode: install
hostname: web1.example.com
locale: en-US
keyboard: us
channel: stable
network:
  mode: dhcp
disks:
  layout: single
  devices: [/dev/sda]
  confirmWipe: true
account:
  username: admin
  sshKeys:
    - ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILOVCx0Utmhvafzmm0HYOckUK9zP6j0GTY3znySw9HGV admin@example.com
reboot: true
```

| Field | What it says |
|---|---|
| `format` | Always `1` |
| `mode` | `install` erases the chosen disks; `restore` installs and then restores a backup; `convert` sets up a running Debian 13 system and is used by the [install script](../existing-server/) |
| `hostname` | The server's name |
| `locale`, `keyboard` | The installed server's language and keyboard layout, such as `de-DE` and `de`; the language is `en-US` when it's left out. What the install writes is in that language wherever the installer has a translation, and so is the server's own screen once it's installed |
| `mirror` | A Debian mirror to install from first, such as one on your network: `http://` or `https://`. Debian's own, `deb.debian.org` and then `ftp.debian.org`, take over when it doesn't answer or fails partway |
| `channel` | The release channel to follow: `stable`, `beta` or `nightly`. Without it, the server follows the channel of the release that installs it, such as `nightly` for a nightly build; see [Which release](../download/#which-release) |
| `network` | `mode: dhcp`, or `mode: static` with `address` (with its prefix length), `gateway` and `dns`. Optionally `interface` (a name or MAC address), `vlan`, and `ipv6` with `mode: auto`, `static` or `off` |
| `disks` | `layout: single` (one disk), `mirror` (two disks in a Btrfs mirror) or `custom` (with `devices` and a Btrfs `profile`). `confirmWipe: true` is required to erase disks; `keepData: true` reinstalls the system and keeps the data of an earlier install |
| `account` | The admin's `username`, and at least one way to sign in: `passwordHash`, `sshKeys` or `githubKeys`, a GitHub user whose public keys are imported |
| `restore` | For `mode: restore`: the old server's backup `destination`, the credentials its secret fields held in `secrets`, the backup `key` and optionally the `snapshot`, [below](#restoring-a-server) |
| `reboot` | Reboot when the install is done |

Name disks so the name can't change between boots, such as `/dev/disk/by-id/nvme-Samsung_SSD_980_1TB_S64ANS0T123456`. Plain names such as `/dev/sda` can move when a USB stick is plugged in.

### Passwords

Answers files never hold passwords, only hashes, in yescrypt or SHA-512 crypt format. Make one with:

```sh
mkpasswd --method=yescrypt
```

or `openssl passwd -6`. SSH keys or `githubKeys` avoid passwords for SSH, but leave the admin without one for the panel: sign in over SSH and run `sudo racksail console reset-password <username>` for a link to choose it, as [the console](../console/#over-ssh) describes.

### A static address

```yaml
network:
  mode: static
  address: 203.0.113.10/24
  gateway: 203.0.113.1
  dns: [9.9.9.9, 149.112.112.112]
  ipv6:
    mode: static
    address: 2001:db8::10/64
    gateway: 2001:db8::1
```

### Two disks as a mirror

```yaml
disks:
  layout: mirror
  devices:
    - /dev/disk/by-id/ata-WDC_WD40EFRX-68N32N0_WD-WCC7K0123456
    - /dev/disk/by-id/ata-WDC_WD40EFRX-68N32N0_WD-WCC7K0654321
  confirmWipe: true
```

### Restoring a server

`mode: restore` installs as usual, then hands the old server's backups to the new panel, which restores them once its backups module is on. The destination is written as the old server had it, with its secret field left out and given under `secrets` instead; the key is the one saved at the key ceremony.

```yaml
format: 1
mode: restore
hostname: web1.example.com
network:
  mode: dhcp
disks:
  layout: single
  devices: [/dev/disk/by-id/nvme-Samsung_SSD_980_1TB_S64ANS0T123456]
  confirmWipe: true
account:
  username: admin
  githubKeys: octocat
restore:
  destination:
    type: s3
    s3:
      endpoint: s3.eu-central-1.amazonaws.com
      bucket: acme-backups
      accessKeyId: AKIAIOSFODNN7EXAMPLE
  secrets:
    s3.secretAccessKey: wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY
  key: BR67-MEWZ-2BAE-DA60-P7SE-7N65-PTKS-G08J-25TA
reboot: true
```

The credentials and the key are written to the new server's state, readable only by the panel, and removed once the restore has started. Keep the answers file itself as safe as the key.

## Checks the installer makes

Beyond the schema, the installer refuses a file when:

- a static address has no prefix length, or the gateway isn't on its network
- a DNS server isn't an IP address
- a single layout names more than one disk, a mirror doesn't name exactly two, or a custom layout has no profile
- a disk isn't a path under `/dev/`
- an install would erase disks without `confirmWipe: true`
- the admin has no password hash, SSH key or GitHub account to sign in with
