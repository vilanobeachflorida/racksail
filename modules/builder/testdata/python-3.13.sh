#!/bin/sh
# Builds Python 3.13.16 for linux/amd64; recipe 5b245d434cfb479344bb4042a7bd7e7e18536e070bd8697d5f51208cfbdf6d5c.
# Written by Racksail's builder; it runs in a Debian trixie build root without network.
set -eu
PREFIX=/opt/racksail/runtimes/builds/5b245d434cfb479344bb4042a7bd7e7e18536e070bd8697d5f51208cfbdf6d5c
SRC=/build/src
WORK=/build/tmp
JOBS="${RACKSAIL_JOBS:-2}"
export LC_ALL=C.UTF-8 HOME="$WORK" TMPDIR="$WORK"
MULTIARCH="$(gcc -print-multiarch)"

step() { printf '==> %s\n' "$*"; }

step 'Unpacking Python 3.13.16'
mkdir -p "$WORK/python"
cp -R --preserve=timestamps "$SRC/python/." "$WORK/python"/
cd "$WORK/python"
step 'Configuring Python 3.13.16'
./configure --prefix="$PREFIX" --with-ensurepip=install --with-lto --enable-optimizations
step 'Compiling Python 3.13.16'
make -j"$JOBS"
step 'Installing Python 3.13.16'
make install
step 'Making the links in the bundle relative'
find "$PREFIX" -type l > "$WORK/links"
while read -r l; do
	t="$(readlink "$l")"
	case "$t" in
	"$PREFIX"/*) ln -sfn "$(realpath -m --relative-to="$(dirname "$l")" "$t")" "$l" ;;
	esac
done < "$WORK/links"
step 'Making the scripts run from wherever the bundle is'
for f in "$PREFIX"/bin/*; do
	[ -f "$f" ] && [ ! -L "$f" ] || continue
	first="$(head -n 1 "$f" | tr -d '\000')"
	case "$first" in
	"#!$PREFIX/bin/python"*)
		interp="${first##*/}"
		{ printf '%s\n' '#!/bin/sh' "'''exec' \"\$(dirname -- \"\$(readlink -f -- \"\$0\")\")/$interp\" \"\$0\" \"\$@\"" "' '''"; tail -n +2 "$f"; } > "$WORK/script"
		cat "$WORK/script" > "$f"
		;;
	esac
done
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
"$PREFIX/bin/python3" -c 'import ssl, sqlite3, zlib, bz2, lzma, ctypes'
step 'Done'
