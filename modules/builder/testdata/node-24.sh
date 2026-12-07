#!/bin/sh
# Builds Node.js 24.22.0 for linux/arm64; recipe 89ca5bb5e9b93441765728a104960650f6714e8c823c06aa2e684a4a0f4321b8.
# Written by Racksail's builder; it unpacks the project's own build without network.
set -eu
PREFIX=/build/prefix
SRC=/build/src
WORK=/build/tmp
export LC_ALL=C.UTF-8 HOME="$WORK" TMPDIR="$WORK"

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
