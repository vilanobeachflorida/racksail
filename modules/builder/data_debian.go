package builder

// Debian releases build roots are made from. Each is taken from
// snapshot.debian.org as it was on one day, so a root made today has the
// same packages as one made next year: the release's last point release,
// with its security updates of that day, for the releases that are gone
// from the mirrors, and a recent day for the current ones.
//
// The snapshots of Debian 8 and 9 are signed only by keys that have since
// expired: Debian 8's by the archive keys of 7 and 8 and its security key,
// which expired in 2020 and 2022, and Debian 9's by those of 8 and 9,
// which expired by May 2025. Roots are made with Debian 13's apt, which
// checks signatures with Sequoia as of when they were made, so those
// snapshots still verify; an apt that checks with gpgv refuses them, which
// is why the builds workflow makes its roots in a Debian 13 container.
// Debian 8's security archive has no arm64, so its arm64 root has the
// point release alone.
//
// Packages are named by what they provide rather than by their Debian
// names, which changed from one release to the next; an empty name means
// the release doesn't have it, which makes the extensions that need it
// unavailable on runtime versions built there. Library versions are what
// extensions check their minimum against.
var debianReleases = []DebianRelease{
	{
		Codename: "jessie", Version: "8", Snapshot: "20180701T000000Z", Security: "jessie/updates", OldKeys: true, EssentialInSteps: true,
		Packages: map[string]string{
			"png": "libpng12-dev", "freetype": "libfreetype6-dev", "ldap": "libldap2-dev", "enchant": "libenchant-dev",
			"c-client": "libc-client2007e-dev", "mpdec": "libmpdec-dev", "avif": "", "maxminddb": "", "argon2": "",
			"ncurses": "libncurses5-dev", "gpgme": "libgpgme11-dev", "rustc": "", "onig": "libonig-dev", "zip": "libzip-dev", "zstd": "",
		},
		Libraries: map[string]string{
			"gcc": "4.9", "openssl": "1.0.1", "icu": "52.1", "librdkafka": "0.8.5", "librabbitmq": "0.5.2",
			"libmemcached": "1.0.18", "libsodium": "1.0.0", "libzip": "0.11.2", "libssh2": "1.4.3", "imagemagick": "6.8.9",
		},
	},
	{
		Codename: "stretch", Version: "9", Snapshot: "20200801T000000Z", Security: "stretch/updates", OldKeys: true,
		Packages: map[string]string{
			"png": "libpng-dev", "freetype": "libfreetype6-dev", "ldap": "libldap2-dev", "enchant": "libenchant-dev",
			"c-client": "libc-client2007e-dev", "mpdec": "libmpdec-dev", "avif": "", "maxminddb": "libmaxminddb-dev",
			"argon2": "libargon2-0-dev", "ncurses": "libncurses5-dev", "gpgme": "libgpgme11-dev", "rustc": "",
			"onig": "libonig-dev", "zip": "libzip-dev", "zstd": "libzstd-dev",
		},
		Libraries: map[string]string{
			"gcc": "6.3", "openssl": "1.1.0", "icu": "57.1", "librdkafka": "0.9.3", "librabbitmq": "0.8.0",
			"libmemcached": "1.0.18", "libsodium": "1.0.11", "libzip": "1.1.2", "libssh2": "1.7.0", "imagemagick": "6.9.7",
		},
	},
	{
		Codename: "buster", Version: "10", Snapshot: "20221001T000000Z", Security: "buster/updates", OldKeys: true,
		Packages: map[string]string{
			"png": "libpng-dev", "freetype": "libfreetype6-dev", "ldap": "libldap2-dev", "enchant": "libenchant-dev",
			"c-client": "libc-client2007e-dev", "mpdec": "libmpdec-dev", "avif": "", "maxminddb": "libmaxminddb-dev",
			"argon2": "libargon2-dev", "ncurses": "libncurses5-dev", "gpgme": "libgpgme-dev", "rustc": "",
			"onig": "libonig-dev", "zip": "libzip-dev", "zstd": "libzstd-dev",
		},
		Libraries: map[string]string{
			"gcc": "8.3", "openssl": "1.1.1", "icu": "63.1", "librdkafka": "0.11.6", "librabbitmq": "0.9.0",
			"libmemcached": "1.0.18", "libsodium": "1.0.17", "libzip": "1.5.1", "libssh2": "1.8.0", "imagemagick": "6.9.10",
		},
	},
	{
		Codename: "bullseye", Version: "11", Snapshot: "20241001T000000Z", Security: "bullseye-security",
		Packages: map[string]string{
			"png": "libpng-dev", "freetype": "libfreetype6-dev", "ldap": "libldap2-dev", "enchant": "libenchant-2-dev",
			"c-client": "libc-client2007e-dev", "mpdec": "libmpdec-dev", "avif": "libavif-dev", "maxminddb": "libmaxminddb-dev",
			"argon2": "libargon2-dev", "ncurses": "libncurses5-dev", "gpgme": "libgpgme-dev", "rustc": "",
			"onig": "libonig-dev", "zip": "libzip-dev", "zstd": "libzstd-dev",
		},
		Libraries: map[string]string{
			"gcc": "10.2", "openssl": "1.1.1", "icu": "67.1", "librdkafka": "1.6.0", "librabbitmq": "0.10.0",
			"libmemcached": "1.0.18", "libsodium": "1.0.18", "libzip": "1.7.3", "libssh2": "1.9.0", "imagemagick": "6.9.11",
		},
	},
	{
		Codename: "bookworm", Version: "12", Snapshot: "20260101T000000Z", Security: "bookworm-security",
		Packages: map[string]string{
			"png": "libpng-dev", "freetype": "libfreetype6-dev", "ldap": "libldap-dev", "enchant": "libenchant-2-dev",
			"c-client": "libc-client2007e-dev", "mpdec": "", "avif": "libavif-dev", "maxminddb": "libmaxminddb-dev",
			"argon2": "libargon2-dev", "ncurses": "libncurses-dev", "gpgme": "libgpgme-dev", "rustc": "rustc",
			"onig": "libonig-dev", "zip": "libzip-dev", "zstd": "libzstd-dev",
		},
		Libraries: map[string]string{
			"gcc": "12.2", "openssl": "3.0", "icu": "72.1", "librdkafka": "2.0.2", "librabbitmq": "0.11.0",
			"libmemcached": "1.1.4", "libsodium": "1.0.18", "libzip": "1.7.3", "libssh2": "1.10.0", "imagemagick": "6.9.11",
		},
	},
	{
		Codename: "trixie", Version: "13", Snapshot: "20260601T000000Z", Security: "trixie-security",
		Packages: map[string]string{
			"png": "libpng-dev", "freetype": "libfreetype-dev", "ldap": "libldap-dev", "enchant": "libenchant-2-dev",
			"c-client": "", "mpdec": "libmpdec-dev", "avif": "libavif-dev", "maxminddb": "libmaxminddb-dev",
			"argon2": "libargon2-dev", "ncurses": "libncurses-dev", "gpgme": "libgpgme-dev", "rustc": "rustc",
			"onig": "libonig-dev", "zip": "libzip-dev", "zstd": "libzstd-dev",
		},
		Libraries: map[string]string{
			"gcc": "14.2", "openssl": "3.5", "icu": "76.1", "librdkafka": "2.8.0", "librabbitmq": "0.15.0",
			"libmemcached": "1.1.4", "libsodium": "1.0.18", "libzip": "1.11.3", "libssh2": "1.11.1", "imagemagick": "7.1.1",
		},
	},
}

// rootPackages are installed in every build root, besides what the
// runtimes built there need: compilers, the tools autotools builds run,
// the unpackers of source archives, and patchelf, which points the
// binaries at the libraries their bundle carries.
var rootPackages = []string{
	"build-essential", "autoconf", "automake", "libtool", "bison", "re2c", "pkg-config", "file",
	"xz-utils", "bzip2", "patchelf", "ca-certificates",
}

// runtimeRootPackages are the headers and tools each runtime's builds
// need, by their names in debianReleases' package maps or as Debian names
// every release shares.
var runtimeRootPackages = map[string][]string{
	PHP: {
		"libxml2-dev", "libssl-dev", "zlib1g-dev", "libsqlite3-dev", "libcurl4-openssl-dev", "libbz2-dev",
		"libjpeg-dev", "png", "freetype", "libwebp-dev", "avif", "libgmp-dev", "libicu-dev", "ldap", "libsasl2-dev",
		"enchant", "c-client", "libkrb5-dev", "libpq-dev", "unixodbc-dev", "libpspell-dev", "libsnmp-dev",
		"libsodium-dev", "libtidy-dev", "libxslt1-dev", "zip", "onig", "libffi-dev", "argon2", "libmcrypt-dev",
		"libmagickwand-dev", "libmemcached-dev", "libyaml-dev", "uuid-dev", "libssh2-1-dev", "librabbitmq-dev",
		"librdkafka-dev", "libevent-dev", "gpgme", "mpdec", "maxminddb", "zstd", "libsystemd-dev",
	},
	Python: {
		"libssl-dev", "zlib1g-dev", "libbz2-dev", "libreadline-dev", "libsqlite3-dev", "ncurses", "libffi-dev",
		"liblzma-dev", "uuid-dev", "libgdbm-dev", "libexpat1-dev",
	},
	Ruby: {"libssl-dev", "libyaml-dev", "zlib1g-dev", "libffi-dev", "libreadline-dev", "libgdbm-dev", "libgmp-dev", "rustc", "libjemalloc-dev"},
	Node: {},
}
