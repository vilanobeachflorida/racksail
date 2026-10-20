#!/bin/sh
# Builds Node.js 24.22.0 for linux/arm64; recipe 809bc458f77433de543bdc91a88ac444b1657221bf3a111fcc1cd3eb2b40e156.
# Written by Racksail's builder; it runs in a Debian trixie build root without network.
set -eu
PREFIX=/opt/racksail/runtimes/node/24.22.0-809bc458f774
SRC=/build/src
WORK=/build/tmp
JOBS="${RACKSAIL_JOBS:-2}"
export LC_ALL=C.UTF-8 HOME="$WORK" TMPDIR="$WORK"
MULTIARCH="$(gcc -print-multiarch)"

step() { printf '==> %s\n' "$*"; }

step 'Unpacking Node.js 24.22.0'
cp -R "$SRC/node/." "$PREFIX/"
step 'Making the links in the bundle relative'
find "$PREFIX" -type l > "$WORK/links"
while read -r l; do
	t="$(readlink "$l")"
	case "$t" in
	"$PREFIX"/*) ln -sfn "$(realpath -m --relative-to="$(dirname "$l")" "$t")" "$l" ;;
	esac
done < "$WORK/links"
step 'Checking the build'
"$PREFIX/bin/node" --version
step 'Done'
