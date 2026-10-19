#!/bin/sh
# Builds Node.js 24.22.0 for linux/arm64; recipe c47709ca926438a26046accdcf2004be8158c924568e3d57c97d176252e69670.
# Written by Racksail's builder; it runs in a Debian trixie build root without network.
set -eu
PREFIX=/opt/racksail/runtimes/node/24.22.0-c47709ca9264
SRC=/build/src
WORK=/build/tmp
JOBS="${RACKSAIL_JOBS:-2}"
export LC_ALL=C.UTF-8 HOME="$WORK" TMPDIR="$WORK"
MULTIARCH="$(gcc -print-multiarch)"

step() { printf '==> %s\n' "$*"; }

step 'Unpacking Node.js 24.22.0'
cp -R "$SRC/node/." "$PREFIX/"
step 'Checking the build'
"$PREFIX/bin/node" --version
step 'Done'
