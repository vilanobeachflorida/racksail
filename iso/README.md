# Installer image

This directory is for the configuration Debian's live-build turns into Racksail's installer ISO, and the branding a machine shows while it boots and installs. [usb/](usb/) is for [the image a server runs from a USB stick with](#the-image-for-usb-sticks).

The ISO is a small network installer for amd64 and arm64 that boots with BIOS or UEFI. It boots Debian's own signed shim, GRUB and kernel, so Secure Boot works, and installs Debian 13 from the official mirrors. A second image adds Debian's non-free firmware for hardware that needs it, and says so in its name and on its boot menu. Both are built in GitHub Actions and published on GitHub Releases, signed like every release (decisions R1 and R2 in [docs/architecture/decisions.md](../docs/architecture/decisions.md)).

## Layout

| Path | For |
|---|---|
| `build.sh` | Builds one image as root on Debian 13: copies the configuration, renders the branding, adds the binary and runs live-build |
| `in-container.sh` | Runs `build.sh` in a Debian 13 container, for `make iso` on any machine |
| `auto/config` | The `lb config` options: architecture, archive areas, bootloaders, Secure Boot, mirrors |
| `config/` | The live-build configuration tree: package lists, hooks, the boot menu and files included in the live system |
| `branding/grub/` | The boot menu theme: its layout and background |
| `branding/plymouth/` | The boot splash |
| `branding/console/` | The console's colors and the message other consoles show |

```sh
make iso                                      # amd64, from bin/racksail-linux-amd64, in a container
make iso ISO_ARCH=arm64 ISO_VARIANT=firmware VERSION=1.2.3
sudo iso/build.sh --arch amd64 --binary bin/racksail-linux-amd64 --version 1.2.3   # on Debian 13
```

The image goes to `dist/racksail-<version>-<arch>.iso`, or `racksail-<version>-<arch>-firmware.iso`. Every file in it carries the commit's time (`SOURCE_DATE_EPOCH`), so building a commit twice gives the same image. `build.sh` refuses an image of 2 GiB or more.

## What the image does

- GRUB shows the boot menu in the Racksail theme, also on the first serial port, and starts the installer after ten seconds. The entries install with the splash, install on the serial console, install with basic graphics (`nomodeset`), and under Utilities check the medium, open the firmware settings, boot from a disk, restart or shut down. On arm64 the menu stays on the firmware's console, which reaches the serial port.
- The kernel runs with `console=tty0` and the serial console (`ttyS0`, or `ttyAMA0` on arm64), and Plymouth shows the Racksail splash.
- The live system has no live-config and no users: root is locked, and the first console runs `racksail install` in place of its login prompt, as does every serial console the kernel was started with. systemd-networkd asks for an address on every wired interface, and systemd-resolved and systemd-timesyncd provide names and the time.
- Nothing listens on the network until the installer starts its browser mode.

## What the image expects of racksail install

The image carries no installer logic of its own. It runs `racksail install` from the binary it ships, at `/usr/local/bin/racksail`, so the terminal installer, the browser mode with its one-time code, unattended installs from an answers file ([spec/schemas/answers.schema.json](../spec/schemas/answers.schema.json)), rescue mode and restoring from a backup all belong to `internal/installer` and are tested there. The image gives it:

- `racksail install` with no arguments, as root, on each console it runs on, with `TERM` set for that console (`linux` or `vt220`), `LANG=C.UTF-8`, and `RACKSAIL_CONSOLE` naming the console, such as `tty1` or `ttyS0`. One instance runs per console, so the installer coordinates between them. It is started again when it exits. Its standard output and error go to that console, so what it says when it stops stays in front of whoever is installing, and in the serial console's log the end-to-end harness keeps; its own logs belong in the journal.
- `/etc/racksail/installer-release`, in the format of os-release: `NAME`, `VERSION`, `VARIANT_ID` (`standard` or `firmware`) and `ARCHITECTURE`. Its presence is how the installer knows it runs from the image, where the install and restore modes may erase disks.
- Answers for an unattended install come from `answers.yaml` at the root of a FAT or ISO 9660 volume labelled `RACKSAIL`, such as a USB stick, or from an `https` URL given as `racksail.answers=` on the kernel command line, which the boot menu lets you add with `e`; answers can hold password hashes and a backup's keys, so plain `http` is refused. The installer waits up to 20 seconds after boot for the volume, reading one it found again if it couldn't at first, and tries the URL for two minutes, since the installer starts before the network is up; answers it still can't get stop the install with the reason on the screen until Enter, as answers that don't pass its checks do. The end-to-end harness uses the USB stick and names disks by their `/dev/disk/by-id/` paths.
- The kernel command line the boot menu's entry gave, whose `console=` values and `nomodeset` the installed server keeps, with its own boot menu on the serial port when the kernel finds a UART there (`/sys/class/tty/ttyS<n>/type` isn't 0), guarded as the image's is, as GRUB shows the error of a serial port it lacks on every boot even when guarded.
- The tools the install engine runs: mmdebstrap and Debian's archive keys, partitioning and file system tools for Btrfs, FAT, ext4 and XFS, mdadm, LVM and cryptsetup to recognize existing volumes, efibootmgr, restic and rsync for restores, and the console's keyboard and font tools.
- The Racksail splash in `/usr/share/plymouth/themes/racksail/` and the boot theme in `/boot/grub/racksail/` on the medium, which an install can copy to the server it sets up.

## The image for USB sticks

A server can run from a USB stick instead of a system disk (decision R6, described in [docs/architecture/usb.md](../docs/architecture/usb.md)). Its image is for amd64 and has the whole system in it, with the software a NAS uses and without an installer. live-build only makes the Debian system; how it starts from a stick, runs in memory and updates is Racksail's own, in [internal/usb](../internal/usb/).

| Path | For |
|---|---|
| `usb/build.sh` | Builds the image as root on Debian 13; `in-container.sh --usb` runs it in a Debian 13 container |
| `usb/auto/config` | The `lb config` options |
| `usb/config/package-lists/` | What every server has, what a NAS uses, and the firmware that is free software |
| `usb/config/includes.chroot_before_packages/` | The boot script that finds the stick, copies the system into memory and checks it, and what it needs in the kernel's start files |
| `usb/config/hooks/normal/` | Which services start, the kernel's headers that ZFS is compiled with, and what is left out to save memory |
| `usb/firmware.list` | The firmware that isn't free software, for the second image |

```sh
make usb                                      # from bin/racksail-linux-amd64, in a container
make usb USB_FLAGS=--firmware VERSION=1.2.3   # with non-free firmware too
sudo iso/usb/build.sh --binary bin/racksail-linux-amd64 --version 1.2.3   # on Debian 13
```

It leaves `dist/racksail-<version>-amd64-usb.img.xz`, which goes on a stick, and the folder `dist/racksail-<version>-amd64-usb/` with the same image's files, which servers update their sticks from. The firmware is a layer over the same Debian system, so a release has that only once. `--debian` takes the Debian system from the files of an image built before, which makes trying a change to Racksail quick.

## Requirements

- Under 2 GiB, with nothing fetched at boot that Debian's mirrors don't provide.
- Branding comes from the default theme's console palette and the files in [brand/](../brand/), so the installer looks like the rest of Racksail. `go test ./iso` checks that the console colors match the theme, that the splash and the boot menu draw the mark as `brand/logo/racksail-mark-dark.svg` does, that the boot menu survives live-build's substitutions, and every image's `lb config`.
- Every image is tested by the end-to-end harness in [test/](../test/): it boots in QEMU, with Secure Boot among the firmware it tries, installs unattended, reboots and runs the API and UI suites.
