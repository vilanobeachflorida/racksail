#!/usr/bin/env bash
# Builds the image Racksail runs from a USB stick with (decision R6). It
# runs as root on Debian 13; make usb and the workflows run it in a Debian
# container.
#
#   iso/usb/build.sh --binary bin/racksail-linux-amd64 --version 1.2.3
#
# In the output folder it leaves racksail-<version>-amd64-usb.img.xz, which
# any image writer puts on a stick, and racksail-<version>-amd64-usb/, the
# same image's files, which servers update their sticks from. With --firmware
# it makes a second image with Debian's non-free firmware, whose names end in
# -firmware.
set -euo pipefail

usage() {
	cat <<'USAGE'
Usage: iso/usb/build.sh --binary FILE --version VERSION [options]

  --binary FILE        the racksail binary for amd64, built with the UI
  --version VERSION    Racksail's version
  --firmware           also make the image with Debian's non-free firmware
  --debian DIR         the files of an image built before, to take its Debian
                       system from instead of building a new one
  --out DIR            where the image goes; dist by default
  --work DIR           where live-build works; build/usb by default
  --mirror URL         Debian mirror to build from
  --security-mirror URL
                       Debian security mirror to build from
USAGE
}

die() {
	echo "iso/usb/build.sh: $*" >&2
	exit 1
}

binary=''
version=''
firmware=no
debian=''
out=dist
work=build/usb
while [ $# -gt 0 ]; do
	case $1 in
	--binary | --version | --debian | --out | --work | --mirror | --security-mirror)
		[ $# -ge 2 ] || die "$1 needs a value"
		;;
	esac
	case $1 in
	--binary) binary=$2; shift 2 ;;
	--version) version=$2; shift 2 ;;
	--firmware) firmware=yes; shift ;;
	--debian) debian=$2; shift 2 ;;
	--out) out=$2; shift 2 ;;
	--work) work=$2; shift 2 ;;
	--mirror) export RACKSAIL_MIRROR=$2; shift 2 ;;
	--security-mirror) export RACKSAIL_SECURITY_MIRROR=$2; shift 2 ;;
	-h | --help) usage; exit 0 ;;
	*) usage >&2; die "unknown option $1" ;;
	esac
done

[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || die "--version must be a version such as 1.2.3"
[ -f "$binary" ] || die "--binary must name the racksail binary for amd64"
[ "$(od -An -c -N4 "$binary" | tr -d ' ')" = '177ELF' ] || die "$binary isn't a Linux binary"
[ "$(od -An -tu2 -j18 -N2 "$binary" | tr -d ' ')" = 62 ] || die "$binary isn't the racksail binary for amd64"
[ "$(id -u)" = 0 ] || die "live-build needs root; run this as root, or make usb to build in a container"
for tool in lb mksquashfs xz; do
	command -v "$tool" >/dev/null || die "$tool is missing; install live-build, squashfs-tools and xz-utils"
done

if [ -n "$debian" ]; then
	[ -f "$debian/image.json" ] || die "--debian must name the folder with the files of an image"
	# The firmware goes into the kernel's start files too, which are made from
	# more than an image has.
	[ "$firmware" = no ] || die "--firmware needs a new Debian system, so it goes without --debian"
	debian=$(realpath "$debian")
fi

repo=$(cd "$(dirname "$0")/../.." && pwd)
binary=$(realpath "$binary")
out=$(realpath -m "$out")
dir=$(realpath -m "$work")
name=racksail-$version-amd64-usb
built=$(date +%s)
mkdir -p "$dir/system" "$out"
# What a build that was cut off left mounted isn't the build's to clear.
! grep -qF " $dir/" /proc/self/mountinfo || die "something is mounted below $dir, perhaps by a build that was cut off; unmount it first"
# The firmware becomes a layer over the Debian system, and Linux can't put one
# over the folders of a container.
[ "$firmware" = no ] || [ "$(stat -f -c %T "$dir")" != overlayfs ] || die "--firmware can't work in $dir, which is an overlay itself, as a container's own folders are; name another folder with --work"

# about prints a field of the image --debian names.
about() {
	sed -n "s/^  \"$1\": \"\\(.*\\)\",\$/\\1/p" "$debian/image.json"
}

# squash packs a folder into a layer. One thread for each processor gives
# the same file whatever their number.
squash() {
	mksquashfs "$@" -comp zstd -Xcompression-level 19 -b 1M -noappend -no-progress -quiet -xattrs-exclude '^system.' >/dev/null
}

echo "Building the USB image of Racksail $version in $dir"
# The packages the last build downloaded stay for this one, but not the small
# system it began with, which has that day's versions.
rm -rf "${dir:?}/racksail" "${dir:?}/image" "${dir:?}/firmware" "$dir/system/cache/bootstrap"
find "$dir/system" -mindepth 1 -maxdepth 1 ! -name cache -exec rm -rf {} +
mkdir -p "$dir/image"
cp -a "$repo/iso/usb/auto" "$repo/iso/usb/config" "$dir/system/"
cd "$dir/system" || exit 1
lb config
root=$dir/system/chroot
if [ -n "$debian" ]; then
	built=$(date -d "$(about built)" +%s)
	unsquashfs -no-progress -quiet -dest "$root" "$debian"/debian-*.squashfs >/dev/null
else
	lb bootstrap
	lb chroot
fi

# Racksail's users get their numbers from the image, like those of Debian's
# packages.
"$binary" usb layer "$dir/racksail"
users=$(sha256sum <"$root/etc/passwd")
chroot "$root" systemd-sysusers - <"$dir/racksail/usr/lib/sysusers.d/racksail.conf"
if [ -n "$debian" ] && [ "$users" != "$(sha256sum <"$root/etc/passwd")" ]; then
	die "this version of Racksail has a user that the Debian system in $debian lacks, so it needs a new one"
fi

# systemd makes its caches again when /usr is newer than they are, which
# the image's never is.
touch --date="@$built" "$root/usr" "$root/etc/.updated" "$root/var/.updated" "$dir/racksail/usr"

if [ -n "$debian" ]; then
	kernel=$(about kernel)
	cp "$debian/vmlinuz" "$debian/initrd" "$debian/headers" "$dir/image/"
	cp "$debian"/debian-*.squashfs "$dir/image/debian.squashfs"
else
	kernel=$(basename "$(find "$root/boot" -name 'vmlinuz-*' | sort -V | tail -1)")
	kernel=${kernel#vmlinuz-}
	cp "$root/boot/vmlinuz-$kernel" "$dir/image/vmlinuz"
	cp "$root/boot/initrd.img-$kernel" "$dir/image/initrd"
	tar --create --file="$dir/image/headers" --directory="$root/headers" --sort=name --mtime="@$built" --owner=0 --group=0 --numeric-owner .
	squash "$root" "$dir/image/debian.squashfs" -wildcards -e 'boot/*' 'proc/*' 'sys/*' 'dev/*' 'run/*' 'tmp/*' headers debootstrap
fi
squash "$dir/racksail" "$dir/image/racksail.squashfs" -all-root

mounted=()
release() {
	for at in "${mounted[@]}"; do
		umount --lazy "$at" || true
	done
	mounted=()
}
trap release EXIT

# enter gives the programs of a system what they need to run in it. What
# is unmounted there later stays mounted outside.
enter() {
	for at in dev proc sys; do
		mount --rbind "/$at" "$1/$at"
		mounted=("$1/$at" "${mounted[@]}")
		mount --make-rslave "$1/$at"
	done
}

# sources lists the source packages a system is made of, by which it shows
# later whether Debian has fixed something in it.
sources() {
	# shellcheck disable=SC2016 # dpkg-query fills these in
	chroot "$1" dpkg-query --show --showformat='${db:Status-Status} ${source:Package} ${source:Version}\n' |
		sed -n 's/^installed //p' | LC_ALL=C sort -u >"$out/$name.sources"
}

cp "$binary" "$dir/racksail-linux-amd64"
mkdir -p "$root/mnt/build"

# finish describes the image whose files are in a folder, makes a stick with
# it and puts both in the output folder. The stick is made inside the system
# it starts, which has the GRUB and shim that go on it.
finish() {
	local files=$1 name=$2
	"$binary" usb image --version "$version+$(date -u -d "@$built" +%Y%m%d)" --kernel "$kernel" --built "$built" "$dir/$files"
	enter "$root"
	mount --bind "$dir" "$root/mnt/build"
	mounted=("$root/mnt/build" "${mounted[@]}")
	chroot "$root" /mnt/build/racksail-linux-amd64 usb stick --image "/mnt/build/$files" --size 3584 "/mnt/build/$name.img"
	release
	rm -rf "${out:?}/$name"
	mv "$dir/$files" "$out/$name"
	xz --threads=0 -2 --stdout "$dir/$name.img" >"$out/$name.img.xz"
	rm -f "$dir/$name.img"
	echo "$out/$name.img.xz: $(($(stat -c %s "$out/$name.img.xz") / 1024 / 1024)) MiB"
}

finish image "$name"
sources "$root"

# The firmware is a layer over the same Debian system, so that a release has
# that once for both images.
if [ "$firmware" = yes ]; then
	over=$dir/firmware
	mkdir -p "$over/changes" "$over/work" "$over/root" "$over/image"
	mount -t overlay -o "lowerdir=$root,upperdir=$over/changes,workdir=$over/work" racksail-firmware "$over/root"
	mounted=("$over/root")
	enter "$over/root"
	# Names don't resolve in the system by itself.
	mount --bind /etc/resolv.conf "$over/root/etc/resolv.conf"
	mounted=("$over/root/etc/resolv.conf" "${mounted[@]}")
	sed -i 's/ main contrib$/ main contrib non-free-firmware/' "$over/root/etc/apt/sources.list"
	mapfile -t packages < <(sed -e 's/#.*//' -e '/^[[:space:]]*$/d' "$repo/iso/usb/firmware.list")
	chroot "$over/root" apt-get update -q
	DEBIAN_FRONTEND=noninteractive chroot "$over/root" apt-get install -y -q --no-install-recommends "${packages[@]}"
	sources "$over/root"
	# The updates of the processors start before anything else does.
	cp "$over/changes/boot/initrd.img-$kernel" "$over/image/initrd"
	chroot "$over/root" sh <"$repo/iso/usb/config/hooks/normal/9900-racksail-trim.hook.chroot"
	release
	squash "$over/changes" "$over/image/firmware.squashfs" -wildcards -e 'boot/*' 'tmp/*' 'var/cache/*' 'var/log/*'
	cp "$out/$name/vmlinuz" "$out/$name/headers" "$over/image/"
	cp "$out/$name"/debian-*.squashfs "$over/image/debian.squashfs"
	cp "$out/$name"/racksail-*.squashfs "$over/image/racksail.squashfs"
	finish firmware/image "$name-firmware"
fi
trap - EXIT
rm -f "$dir/racksail-linux-amd64"

# The system the image was made from goes; the package cache stays for the
# next build.
lb clean
# A container builds as root; give what it made to whoever started it.
if [ -n "${HOST_UID:-}" ]; then
	chown -R "$HOST_UID:${HOST_GID:-$HOST_UID}" "$out" "$dir"
fi
