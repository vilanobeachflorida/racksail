#!/bin/sh
# Builds PHP 8.5.11 for linux/arm64; recipe ee9564c4fab6f2f10b1fc39ae89fd981b096ed3d6d52c8b407005ad1413d3aae.
# Written by Racksail's builder; it runs in a Debian trixie build root without network.
set -eu
PREFIX=/opt/racksail/runtimes/builds/ee9564c4fab6f2f10b1fc39ae89fd981b096ed3d6d52c8b407005ad1413d3aae
SRC=/build/src
WORK=/build/tmp
JOBS="${RACKSAIL_JOBS:-2}"
export LC_ALL=C.UTF-8 HOME="$WORK" TMPDIR="$WORK"
MULTIARCH="$(gcc -print-multiarch)"

step() { printf '==> %s\n' "$*"; }

step 'Unpacking PHP 8.5.11'
mkdir -p "$WORK/php"
cp -R --preserve=timestamps "$SRC/php/." "$WORK/php"/
mkdir -p /build/tmp/compat/include "/build/tmp/compat/lib/$MULTIARCH"
for h in gmp.h; do
	if [ -e "/usr/include/$MULTIARCH/$h" ]; then ln -sf "/usr/include/$MULTIARCH/$h" /build/tmp/compat/include/$h; fi
done
for l in libgmp.so; do
	if [ -e "/usr/lib/$MULTIARCH/$l" ]; then ln -sf "/usr/lib/$MULTIARCH/$l" "/build/tmp/compat/lib/$MULTIARCH/$l"; fi
done
cd "$WORK/php"
step 'Configuring PHP 8.5.11'
./configure \
	--prefix="$PREFIX" \
	--with-config-file-path="$PREFIX/etc" \
	--with-config-file-scan-dir="$PREFIX/etc/conf.d" \
	--with-libdir="lib/$MULTIARCH" \
	--enable-fpm \
	--disable-cgi \
	--with-openssl \
	--with-zlib \
	--with-fpm-systemd \
	--enable-zts
step 'Compiling PHP 8.5.11'
make -j"$JOBS"
step 'Installing PHP 8.5.11'
make install
mkdir -p "$PREFIX/etc/conf.d"
cp php.ini-production "$PREFIX/etc/php.ini"
step 'Building xhprof 2.3.10'
mkdir -p "$WORK/pecl/xhprof"
cp -R --preserve=timestamps "$SRC/pecl-xhprof/." "$WORK/pecl/xhprof"/
cd "$(find "$WORK/pecl/xhprof" -maxdepth 3 -name config.m4 | awk '{ print length($0), $0 }' | sort -n | head -n 1 | cut -d' ' -f2- | xargs dirname)"
"$PREFIX/bin/phpize"
./configure --with-php-config="$PREFIX/bin/php-config"
make -j"$JOBS"
make install
step 'Writing the ini files'
EXTDIR="$("$PREFIX/bin/php-config" --extension-dir)"
EXTDIR='${RACKSAIL_PHP_ROOT}'"/${EXTDIR#"$PREFIX"/}"
{
	echo '; The extensions this build loads, from wherever the bundle is.'
	echo "extension_dir = \"$EXTDIR\""
	echo 'extension = xhprof.so'
} > "$PREFIX/etc/conf.d/10-extensions.ini"
step 'Making PHP run from wherever the bundle is'
mkdir -p "$PREFIX/libexec"
for f in "$PREFIX"/bin/* "$PREFIX"/sbin/*; do
	[ -f "$f" ] && [ ! -L "$f" ] || continue
	file -b "$f" | grep -q '^ELF' || continue
	name="${f##*/}"
	mv "$f" "$PREFIX/libexec/$name"
	cat > "$f" <<EOF
#!/bin/sh
# Runs $name from this bundle, wherever it is.
root="\$(readlink -f -- "\$0")" && root="\${root%/*/*}"
PHPRC="\$root/etc" PHP_INI_SCAN_DIR="\$root/etc/conf.d" RACKSAIL_PHP_ROOT="\$root"
export PHPRC PHP_INI_SCAN_DIR RACKSAIL_PHP_ROOT
exec "\$root/libexec/$name" "\$@"
EOF
	chmod 755 "$f"
done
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
	"#!$PREFIX/bin/php"*)
		interp="${first##*/}"
		{ printf '%s\n' '#!/usr/bin/env php'; tail -n +2 "$f"; } > "$WORK/script"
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
"$PREFIX/bin/php" -v
"$PREFIX/bin/php" -m > "$WORK/modules"
for m in 'Zend OPcache' xhprof; do
	grep -qix "$m" "$WORK/modules" || { echo "The build doesn't load $m." >&2; exit 1; }
done
step 'Done'
