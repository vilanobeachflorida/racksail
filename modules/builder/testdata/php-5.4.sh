#!/bin/sh
# Builds PHP 5.4.45 for linux/amd64; recipe 61c97154949f36fc6a32aae83001ecb4c549e52d0307f3e841abcd173177251d.
# Written by Racksail's builder; it runs in a Debian jessie build root without network.
set -eu
PREFIX=/opt/racksail/runtimes/php/5.4.45-61c97154949f
SRC=/build/src
WORK=/build/tmp
JOBS="${RACKSAIL_JOBS:-2}"
export LC_ALL=C.UTF-8 HOME="$WORK" TMPDIR="$WORK"
MULTIARCH="$(gcc -print-multiarch)"

step() { printf '==> %s\n' "$*"; }

step 'Unpacking PHP 5.4.45'
mkdir -p "$WORK/php"
cp -R "$SRC/php/." "$WORK/php"/
mkdir -p /build/tmp/compat/include "/build/tmp/compat/lib/$MULTIARCH"
for h in gmp.h; do
	if [ -e "/usr/include/$MULTIARCH/$h" ]; then ln -sf "/usr/include/$MULTIARCH/$h" /build/tmp/compat/include/$h; fi
done
for l in libgmp.so; do
	if [ -e "/usr/lib/$MULTIARCH/$l" ]; then ln -sf "/usr/lib/$MULTIARCH/$l" "/build/tmp/compat/lib/$MULTIARCH/$l"; fi
done
cd "$WORK/php"
step 'Configuring PHP 5.4.45'
./configure \
	--prefix="$PREFIX" \
	--with-config-file-path="$PREFIX/etc" \
	--with-config-file-scan-dir="$PREFIX/etc/conf.d" \
	--with-libdir="lib/$MULTIARCH" \
	--enable-fpm \
	--disable-cgi \
	--with-openssl \
	--with-zlib \
	--without-pear \
	--with-gmp=/build/tmp/compat \
	--with-mcrypt \
	--with-mysql=mysqlnd
step 'Compiling PHP 5.4.45'
make -j"$JOBS"
step 'Installing PHP 5.4.45'
make install
mkdir -p "$PREFIX/etc/conf.d"
cp php.ini-production "$PREFIX/etc/php.ini"
step 'Building opcache 7.0.5'
mkdir -p "$WORK/pecl/opcache"
cp -R "$SRC/pecl-opcache/." "$WORK/pecl/opcache"/
cd "$(find "$WORK/pecl/opcache" -maxdepth 3 -name config.m4 | awk '{ print length($0), $0 }' | sort -n | head -n 1 | cut -d' ' -f2- | xargs dirname)"
"$PREFIX/bin/phpize"
./configure --with-php-config="$PREFIX/bin/php-config"
make -j"$JOBS"
make install
step 'Building sodium 1.0.7'
mkdir -p "$WORK/pecl/sodium"
cp -R "$SRC/pecl-sodium/." "$WORK/pecl/sodium"/
cd "$(find "$WORK/pecl/sodium" -maxdepth 3 -name config.m4 | awk '{ print length($0), $0 }' | sort -n | head -n 1 | cut -d' ' -f2- | xargs dirname)"
"$PREFIX/bin/phpize"
./configure --with-php-config="$PREFIX/bin/php-config"
make -j"$JOBS"
make install
step 'Writing the ini files'
cat > "$PREFIX/etc/conf.d/10-extensions.ini" <<'EOF'
; The extensions this build loads.
zend_extension=opcache.so
extension=libsodium.so
EOF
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
	file -b "$f" | grep -q '^ELF' || continue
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
for m in gmp mcrypt mysql 'Zend OPcache' sodium; do
	grep -qix "$m" "$WORK/modules" || { echo "The build doesn't load $m." >&2; exit 1; }
done
step 'Done'
