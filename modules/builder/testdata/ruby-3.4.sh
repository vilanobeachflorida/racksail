#!/bin/sh
# Builds Ruby 3.4.11 for linux/amd64; recipe 3b35d77d1d3385fd1fd5b6c40829129dce3ded832c5c51fb0d532ee7871711cf.
# Written by Racksail's builder; it runs in a Debian trixie build root without network.
set -eu
PREFIX=/opt/racksail/runtimes/builds/3b35d77d1d3385fd1fd5b6c40829129dce3ded832c5c51fb0d532ee7871711cf
SRC=/build/src
WORK=/build/tmp
JOBS="${RACKSAIL_JOBS:-2}"
export LC_ALL=C.UTF-8 HOME="$WORK" TMPDIR="$WORK"
MULTIARCH="$(gcc -print-multiarch)"

step() { printf '==> %s\n' "$*"; }

step 'Unpacking Ruby 3.4.11'
mkdir -p "$WORK/ruby"
cp -R --preserve=timestamps "$SRC/ruby/." "$WORK/ruby"/
cd "$WORK/ruby"
step 'Configuring Ruby 3.4.11'
./configure --prefix="$PREFIX" --disable-install-doc --enable-load-relative --enable-yjit
step 'Compiling Ruby 3.4.11'
make -j"$JOBS"
step 'Installing Ruby 3.4.11'
make install
step 'Making the links in the bundle relative'
find "$PREFIX" -type l > "$WORK/links"
while read -r l; do
	t="$(readlink "$l")"
	case "$t" in
	"$PREFIX"/*) ln -sfn "$(realpath -m --relative-to="$(dirname "$l")" "$t")" "$l" ;;
	esac
done < "$WORK/links"
step 'Bundling the libraries'
LIBS="$PREFIX/lib/racksail"
mkdir -p "$LIBS"
is_glibc() {
	case "$1" in
	ld-linux-x86-64.so.*|ld-linux-aarch64.so.*|libc.so.*|libm.so.*|libpthread.so.*|libdl.so.*|librt.so.*|libresolv.so.*|libutil.so.*|libcrypt.so.*|libnsl.so.*|libanl.so.*|libmvec.so.*|libBrokenLocale.so.*|libnss_*.so.*|linux-vdso.so.*) return 0 ;;
	esac
	return 1
}
find "$PREFIX" -type f ! -path "$LIBS/*" > "$WORK/files"
while read -r f; do
	file -b "$f" | grep -qE '^ELF [^,]*(executable|shared object), .*dynamically linked' || continue
	ldd "$f" 2>/dev/null | awk '$2 == "=>" && $3 ~ /^\// { print $3 }' | while read -r lib; do
		name="$(basename "$lib")"
		is_glibc "$name" && continue
		[ -e "$LIBS/$name" ] || cp -L "$lib" "$LIBS/$name"
	done
	echo "$f" >> "$WORK/elves"
done < "$WORK/files"
touch "$WORK/elves"
chmod u+w "$LIBS"/* 2>/dev/null || true
for lib in "$LIBS"/*; do
	[ -e "$lib" ] || continue
	patchelf --set-rpath '$ORIGIN' "$lib"
done
while read -r f; do
	rel="$(realpath --relative-to="$(dirname "$f")" "$LIBS")"
	chmod u+w "$f"
	patchelf --set-rpath "\$ORIGIN/$rel" "$f"
done < "$WORK/elves"
step 'Checking the build'
"$PREFIX/bin/ruby" -e 'require "openssl"; require "zlib"; puts RUBY_DESCRIPTION'
step 'Done'
