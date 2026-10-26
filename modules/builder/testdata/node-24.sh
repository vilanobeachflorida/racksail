#!/bin/sh
# Builds Node.js 24.22.0 for linux/arm64; recipe b01bbdf6c7dc3d6d31ce427a78d3f3d24ac8793dfa8a461be603f9025ccce872.
# Written by Racksail's builder; it unpacks the project's own build without network.
set -eu
PREFIX=/build/prefix
SRC=/build/src
WORK=/build/tmp
JOBS="${RACKSAIL_JOBS:-2}"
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
