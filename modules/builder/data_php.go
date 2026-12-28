package builder

// PHP releases: every release of each line from 5.4 on the builder has
// had, with the checksum php.net publishes for its source archive, and the
// Debian release of its years whose build root builds it. Releases are
// only ever added: a recipe pinned to a release keeps building, and keeps
// its hash, after a newer one of its line arrives, and a recipe that names
// a line moves to the newest. testdata/releases.txt lists every release
// and PECL release the tables have had, which TestTablesOnlyGrow checks. Lines up to 7.0 build
// on Debian 8, with OpenSSL 1.0 and the freetype-config those versions
// look for; 7.1 to 7.3 on Debian 9, the first with OpenSSL 1.1; 7.4 on
// Debian 10; 8.0 and 8.1 on Debian 11; 8.2 to 8.4 on Debian 12 with
// OpenSSL 3; and 8.5 on Debian 13.
var phpReleases = []Release{
	phpRelease("5.4.45", "tar.gz", "25bc4723955f4e352935258002af14a14a9810b491a19400d76fcdfa9d04b28f", 15879453, "jessie", true),
	phpRelease("5.5.38", "tar.xz", "cb527c44b48343c8557fe2446464ff1d4695155a95601083e5d1f175df95580f", 11077780, "jessie", true),
	phpRelease("5.6.40", "tar.xz", "1369a51eee3995d7fbd1c5342e5cc917760e276d561595b6052b21ace2656d1c", 12472236, "jessie", true),
	phpRelease("7.0.33", "tar.xz", "ab8c5be6e32b1f8d032909dedaaaa4bbb1a209e519abb01a52ce3914f9a13d96", 12033040, "jessie", true),
	phpRelease("7.1.33", "tar.xz", "bd7c0a9bd5433289ee01fd440af3715309faf583f75832b64fe169c100d52968", 12370228, "stretch", true),
	phpRelease("7.2.34", "tar.xz", "409e11bc6a2c18707dfc44bc61c820ddfd81e17481470f3405ee7822d8379903", 12309432, "stretch", true),
	phpRelease("7.3.33", "tar.xz", "166eaccde933381da9516a2b70ad0f447d7cec4b603d07b9a916032b215b90cc", 12143820, "stretch", true),
	phpRelease("7.4.33", "tar.xz", "924846abf93bc613815c55dd3f5809377813ac62a9ec4eb3778675b82a27b927", 10420144, "buster", true),
	phpRelease("8.0.30", "tar.xz", "216ab305737a5d392107112d618a755dc5df42058226f1670e9db90e77d777d9", 10821076, "bullseye", true),
	phpRelease("8.1.34", "tar.xz", "ffa9e0982e82eeaea848f57687b425ed173aa278fe563001310ae2638db5c251", 11903896, "bullseye", true),
	phpRelease("8.2.34", "tar.xz", "5351330c54de240f54f7527c26ef292e239749e6fe11db0330acb5317e02bb39", 12174884, "bookworm", false),
	phpRelease("8.2.36", "tar.xz", "df50a00d2b453096608bf2bd98a9fab9a3df8678a77b93011b65c3cfe9a018fa", 12229968, "bookworm", false),
	phpRelease("8.2.37", "tar.xz", "aa378de49f461ec66f17e9f6ed6df755452744680fad67275df60e70b40c4263", 12255200, "bookworm", false),
	phpRelease("8.3.35", "tar.xz", "ff4630fbbbd94359134b7d3c223db59329905bdc4f5a9ef93d257b48e358619a", 12623068, "bookworm", false),
	phpRelease("8.3.37", "tar.xz", "0237af84478b7a7649d3964153f1b8653d622550b846f56d63062de683fb86bb", 12682796, "bookworm", false),
	phpRelease("8.3.38", "tar.xz", "c66ae4a604629c44af9a702a60961053cbc989c3b1796c5d8f525a5a8f0ea415", 12701908, "bookworm", false),
	phpRelease("8.4.26", "tar.xz", "32a2de53862ad44ed4a5005244ce4f1b50c271e74dced215449a4443b40569f1", 13791528, "bookworm", false),
	phpRelease("8.4.28", "tar.xz", "0c8ec360e5dd8154f270b2fd50cd44ecc824e6ee39c85f911312b80d4daecd72", 13911008, "bookworm", false),
	phpRelease("8.4.29", "tar.xz", "f9b561a9990affaf48d0bec376a6b8c15c3324db0eac178b2a90a31bd285db47", 13983612, "bookworm", false),
	phpRelease("8.5.11", "tar.xz", "d9be75c08e8c316f4c8f4194d8fbe1750a15f6a6d9d4e3fe72082abeeb800360", 14469364, "trixie", false),
	phpRelease("8.5.13", "tar.xz", "607602acaf0c3061818e9916ec44a058e8b3d43959a83862b9cd3ec7bf5b785f", 14600508, "trixie", false),
	phpRelease("8.5.14", "tar.xz", "1aa2b57cb65747377cb76c54c21780b6fb5b1906af431f8e2812e5ab3435e17e", 14680344, "trixie", false),
}

func phpRelease(version, format, sha256 string, size int64, debian string, eol bool) Release {
	return Release{
		Runtime: PHP, Version: version, Debian: debian, EndOfLife: eol,
		Source: Download{URL: "https://www.php.net/distributions/php-" + version + "." + format, SHA256: sha256, Size: size},
	}
}

// pecl is a PECL release whose module has the package's name.
func pecl(pkg, version, sha256 string, size int64, configure ...string) PECLRelease {
	return PECLRelease{Package: pkg, Version: version, SHA256: sha256, Size: size, Configure: configure}
}

// peclBuild is a build from one PECL release for a range of lines.
func peclBuild(from, to string, p PECLRelease, packages []string, needs ...LibraryNeed) ExtensionBuild {
	return ExtensionBuild{From: from, To: to, PECL: []PECLRelease{p}, Packages: packages, Needs: needs}
}

// bundled is a build from PHP's own sources for a range of lines.
func bundled(from, to string, configure []string, packages ...string) ExtensionBuild {
	return ExtensionBuild{From: from, To: to, Configure: configure, Packages: packages}
}

// phpBase are the options every PHP build has, and the extensions they
// build in. Recipes add the extensions in phpExtensions.
var phpBase = []string{
	"ctype", "dom", "fileinfo", "filter", "hash", "iconv", "json", "libxml", "mysqlnd", "openssl", "pcre", "pdo",
	"pdo_sqlite", "phar", "posix", "session", "simplexml", "sqlite3", "tokenizer", "xml", "xmlreader", "xmlwriter", "zlib",
}

// phpExtensions are the extensions recipes can add: PHP's own, built with
// the options of its configure script, and PECL's, built against it.
var phpExtensions = []Extension{
	{Name: "amqp", Summary: "RabbitMQ and other AMQP 0-9-1 brokers", Builds: []ExtensionBuild{
		peclBuild("5.4", "5.5", pecl("amqp", "1.9.4", "b66b8b8264749cb7a69ae4d09665dad1559b6c4f01430206c8e4187bcd8c782d", 102604), []string{"librabbitmq-dev"}, LibraryNeed{"librabbitmq", "0.5.2"}),
		peclBuild("5.6", "7.3", pecl("amqp", "1.11.0", "dc5212b4785f59955118a219bbfbcedb7aa6ab2a91e8038a0ad1898f331c2f08", 108493), []string{"librabbitmq-dev"}, LibraryNeed{"librabbitmq", "0.7.1"}),
		{From: "7.4", Packages: []string{"librabbitmq-dev"}, Needs: []LibraryNeed{{"librabbitmq", "0.8.0"}}, PECL: []PECLRelease{
			pecl("amqp", "2.3.0", "05120c822763743d5f2d527d9a57e6d570f00004f21872afc052d098ed0b621a", 155219),
			pecl("amqp", "2.2.0", "5ae624bd785e299523f6132c204bd562cc73066dd33a10a12aa96389f55a4de7", 119893),
		}},
	}},
	{Name: "apcu", Summary: "In-memory cache for user data", Builds: []ExtensionBuild{
		peclBuild("5.4", "5.6", pecl("apcu", "4.0.11", "454f302ec13a6047ca4c39e081217ce5a61bbea815aec9c1091fb849e70b4d00", 119535), nil),
		{From: "7.0", PECL: []PECLRelease{
			pecl("apcu", "5.2.0", "3ee4330c8405c30f2befa8af0824d634cd8a08abf0393f999a56d2e44069281b", 98186),
			pecl("apcu", "5.1.28", "ca9c1820810a168786f8048a4c3f8c9e3fd941407ad1553259fb2e30b5f057bf", 94004),
		}},
	}},
	{Name: "ast", Summary: "PHP's abstract syntax tree, for static analysers", Builds: []ExtensionBuild{
		peclBuild("7.0", "7.1", pecl("ast", "1.0.16", "45bda34b780c4661ce77cf65cd8a504fb56526d4b456edcc97d791c86f3879ce", 50369), nil),
		{From: "7.2", PECL: []PECLRelease{
			pecl("ast", "1.1.4", "28728fb8bfd8b0eddccd241f92f0be0a45d83250e5a0cd6e1876c0c533ab3658", 56819),
			pecl("ast", "1.1.3", "528b54aabcfce6bf0e94b5940a73cca357d4a52fad9fef4cd4dc025abc1a9fbd", 56561),
		}},
	}},
	{Name: "bcmath", Summary: "Arbitrary precision arithmetic", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--enable-bcmath"})}},
	{Name: "bz2", Summary: "bzip2 compression", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--with-bz2"}, "libbz2-dev")}},
	{Name: "calendar", Summary: "Calendar conversions", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--enable-calendar"})}},
	{Name: "curl", Summary: "HTTP and other transfers through libcurl", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--with-curl"}, "libcurl4-openssl-dev")}},
	{Name: "dba", Summary: "Database-style key and value files", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--enable-dba"})}},
	{Name: "decimal", Summary: "Correctly rounded decimal arithmetic", Builds: []ExtensionBuild{
		peclBuild("7.0", "7.3", pecl("decimal", "1.4.0", "be24dbaf6ed75b1ec059e3ddd95ad49775e7b6d53b140278973eb3529e181b3e", 40155), []string{"mpdec"}),
		peclBuild("7.4", "8.1", pecl("decimal", "1.5.3", "168bdcc445e1557b889df5e46313825f2abc77c5d7cfb7a4215063d2f7ca4a97", 40574), []string{"mpdec"}),
		peclBuild("8.2", "", pecl("decimal", "2.0.1", "026e30f71016d25f267f9b38ab80a94bed4779e05e9ff5f48d9b08bf1c18d204", 78574), []string{"mpdec"}),
	}},
	{Name: "ds", Summary: "Efficient data structures", Builds: []ExtensionBuild{
		peclBuild("7.0", "7.2", pecl("ds", "1.3.0", "0114b146e1036d75a83cd438200df73db030b5d12b8c687843809d1d0cec91be", 52494), nil),
		peclBuild("7.3", "7.3", pecl("ds", "1.4.0", "a9b930582de8054e2b1a3502bec9d9e064941b5b9b217acc31e4b47f442b93ef", 53121), nil),
		peclBuild("7.4", "8.1", pecl("ds", "1.6.0", "7c5eaa693e49f43962fa8afa863c51000dc620048dcf9442453c27ca151e291e", 53247), nil),
		peclBuild("8.2", "", pecl("ds", "2.0.0", "52dfed624fbca90ad9e426f7f91a0929db3575a1b8ff6ea0cf2606b7edbc3940", 43698), nil),
	}},
	{Name: "enchant", Summary: "Spell checking through Enchant", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--with-enchant"}, "enchant")}},
	{Name: "event", Summary: "Event loops through libevent", Requires: []string{"sockets"}, Builds: []ExtensionBuild{
		peclBuild("5.4", "", pecl("event", "3.1.6", "5b74554c6370aae8c284c8110fe27e071d3f663953c3eb762ffc429b0a3c83a2", 205292,
			"--with-event-core", "--with-event-extra", "--with-event-openssl"), []string{"libevent-dev"}),
	}},
	{Name: "excimer", Summary: "Low-overhead sampling profiler", Builds: []ExtensionBuild{
		peclBuild("7.1", "", pecl("excimer", "1.2.6", "7b5fe1f68f2b1a62bd0394d4bf165eafe6b7ceb3fc20ab885e733d356db0d034", 39925), nil),
	}},
	{Name: "exif", Summary: "Image metadata", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--enable-exif"})}},
	{Name: "ffi", Summary: "Calling C libraries from PHP", Builds: []ExtensionBuild{bundled("7.4", "", []string{"--with-ffi"}, "libffi-dev")}},
	{Name: "ftp", Summary: "FTP client", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--enable-ftp"})}},
	{Name: "gd", Summary: "Image creation and editing", Builds: []ExtensionBuild{
		bundled("5.4", "5.6", []string{"--with-gd", "--with-jpeg-dir=/usr", "--with-png-dir=/usr", "--with-freetype-dir=/usr"}, "libjpeg-dev", "png", "freetype"),
		bundled("7.0", "7.3", []string{"--with-gd", "--with-jpeg-dir=/usr", "--with-png-dir=/usr", "--with-freetype-dir=/usr", "--with-webp-dir=/usr"}, "libjpeg-dev", "png", "freetype", "libwebp-dev"),
		bundled("7.4", "8.0", []string{"--enable-gd", "--with-jpeg", "--with-webp", "--with-freetype"}, "libjpeg-dev", "png", "freetype", "libwebp-dev"),
		bundled("8.1", "", []string{"--enable-gd", "--with-jpeg", "--with-webp", "--with-freetype", "--with-avif"}, "libjpeg-dev", "png", "freetype", "libwebp-dev", "avif"),
	}},
	{Name: "gettext", Summary: "Translations through gettext", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--with-gettext"})}},
	{Name: "gmp", Summary: "Arbitrary precision integers through GMP", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--with-gmp=" + compatDir}, "libgmp-dev")}},
	{Name: "gnupg", Summary: "OpenPGP through GnuPG", Builds: []ExtensionBuild{
		peclBuild("5.4", "", pecl("gnupg", "1.5.4", "4d4a0980759bf259e4129ef02cb592bbeb103b4005e7b4bb6945d79488951a50", 47874), []string{"gpgme"}),
	}},
	{Name: "grpc", Summary: "gRPC client", Builds: []ExtensionBuild{
		peclBuild("5.5", "5.6", pecl("grpc", "1.33.1", "aa26eb1fb0d66216f709105d2605a8a72b20407076d1e9bb0bd7cb17a277582c", 3998366), []string{"zlib1g-dev"}),
		peclBuild("7.0", "", pecl("grpc", "1.84.0", "555716233a5cc9a6baa605719f87b7688a88fb8bfdd9b4493396276244d56625", 7130388), []string{"zlib1g-dev"}, LibraryNeed{"gcc", "8"}),
	}},
	{Name: "igbinary", Summary: "Compact binary serializer", Builds: []ExtensionBuild{
		peclBuild("5.4", "5.6", pecl("igbinary", "2.0.8", "bacbab1172e073b1857dc07a486bfdaca6d60fbed678ce0f4b37cd018ef5b680", 76708), nil),
		// The stable release comes first, so recipes build it unless they
		// pin the release candidate, which recipes made before kept.
		{From: "7.0", To: "8.4", PECL: []PECLRelease{
			pecl("igbinary", "3.2.16", "8bf25d465abc7973d9e2c9a3039a5f8eea635b23bc1477017ff3999ff95836da", 103279),
			pecl("igbinary", "3.2.17RC1", "91da821443db125282a6aea039f24588dd28ff5d71e8187f6ecc41165bceafbc", 103412),
		}},
		// PHP 8.5 support came first in a release candidate, which PECL
		// lists as stable; recipes that got it keep it.
		peclBuild("8.5", "", pecl("igbinary", "3.2.17RC1", "91da821443db125282a6aea039f24588dd28ff5d71e8187f6ecc41165bceafbc", 103412), nil),
	}},
	{Name: "imagick", Summary: "Image processing through ImageMagick", Builds: []ExtensionBuild{
		peclBuild("5.4", "5.5", pecl("imagick", "3.7.0", "5a364354109029d224bcbb2e82e15b248be9b641227f45e63425c06531792d3e", 360138), []string{"libmagickwand-dev"}),
		peclBuild("5.6", "", pecl("imagick", "3.8.1", "3a3587c0a524c17d0dad9673a160b90cd776e836838474e173b549ed864352ee", 364008), []string{"libmagickwand-dev"}),
	}},
	{Name: "imap", Summary: "IMAP, POP3 and NNTP mailboxes", Builds: []ExtensionBuild{
		bundled("5.4", "8.3", []string{"--with-imap", "--with-imap-ssl", "--with-kerberos"}, "c-client", "libkrb5-dev"),
		peclBuild("8.4", "", pecl("imap", "1.0.3", "0c2c0b1f94f299004be996b85a424e3d11ff65ac0a3c980db3213289a4a3faaf", 63476,
			"--with-imap", "--with-imap-ssl", "--with-kerberos"), []string{"c-client", "libkrb5-dev"}),
	}},
	{Name: "intl", Summary: "Internationalization through ICU", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--enable-intl"}, "libicu-dev")}},
	{Name: "ldap", Summary: "LDAP directories", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--with-ldap", "--with-ldap-sasl"}, "ldap", "libsasl2-dev")}},
	{Name: "mailparse", Summary: "Email message parsing", Requires: []string{"mbstring"}, Builds: []ExtensionBuild{
		peclBuild("5.4", "5.6", pecl("mailparse", "2.1.6", "73705197d2b2ee782efa5477eb2a21432f592c2cb05a72c3a037bbe39e02b5cc", 36538), nil),
		peclBuild("7.0", "7.2", pecl("mailparse", "3.0.4", "9da0ab0f15323f8265fcfb867f0318ec985b306007cff1f7653cb61e477d563b", 940428), nil),
		{From: "7.3", PECL: []PECLRelease{
			pecl("mailparse", "3.2.3", "abd4264cea71c6c3cf317f30415760e7648542d440087528105c53c41c09679b", 960684),
			pecl("mailparse", "3.2.2", "3d7219423e72e01bc525b2b3307724ebf5820aba642a122cbd4876f50c1db073", 960188),
			pecl("mailparse", "3.2.0", "cc5111ae17bfa36efcc5ef23dcf75b6501593ac264c196aad3e39cd4ad765332", 953328),
		}},
	}},
	{Name: "maxminddb", Summary: "MaxMind GeoIP2 databases", Builds: []ExtensionBuild{
		{From: "7.2", Packages: []string{"maxminddb"}, PECL: []PECLRelease{
			pecl("maxminddb", "1.15.0", "49412f02d31d28861f56c05f043ed21a1e8c444b53ac47292da502a4d1fdaa2b", 24185),
			pecl("maxminddb", "1.14.0", "c06351f1360bd651057ea73e0186d8fec744292839a4b49c71ce886072c4fff7", 23065),
		}},
	}},
	{Name: "mbstring", Summary: "Multibyte strings", Builds: []ExtensionBuild{
		bundled("5.4", "7.3", []string{"--enable-mbstring"}),
		bundled("7.4", "", []string{"--enable-mbstring"}, "onig"),
	}},
	{Name: "mcrypt", Summary: "The mcrypt ciphers, for old code that still needs them", Builds: []ExtensionBuild{
		bundled("5.4", "7.1", []string{"--with-mcrypt"}, "libmcrypt-dev"),
		peclBuild("7.2", "", pecl("mcrypt", "1.0.9", "2a9ef0817d3bf677f6d7baf8e325629a2758974735d8abad6566384788d424a5", 27142), []string{"libmcrypt-dev"}),
	}},
	{Name: "memcache", Summary: "Memcached client, the original API", Builds: []ExtensionBuild{
		peclBuild("5.4", "5.6", pecl("memcache", "2.2.7", "73006c02194a5a7c196c6488d449e5f8c75573a73568fe1a94b15157c147305d", 36459), []string{"zlib1g-dev"}),
		peclBuild("7.0", "7.4", pecl("memcache", "4.0.5.2", "7b7667813baea003671f174bbec849e43ff235a8ea4ab7e36c3a0380c2a9ed63", 75061), []string{"zlib1g-dev"}),
		peclBuild("8.0", "", pecl("memcache", "8.2", "b3f0640eacdeb9046c6c86a1546d7fb8a4e9f219e5d9a36a287e59b2dd8208e5", 78413), []string{"zlib1g-dev"}),
	}},
	{Name: "memcached", Summary: "Memcached client through libmemcached", Builds: []ExtensionBuild{
		peclBuild("5.4", "5.6", pecl("memcached", "2.2.0", "17b9600f6d4c807f23a3f5c45fcd8775ca2e61d6eda70370af2bef4c6e159f58", 70449), []string{"libmemcached-dev", "zlib1g-dev"}),
		peclBuild("7.0", "", pecl("memcached", "3.4.0", "c163434eb0da97c8f45c7ad41d979d381f8b81c49402b1b90b063987fb37972e", 93288), []string{"libmemcached-dev", "zlib1g-dev"}, LibraryNeed{"libmemcached", "1.0.18"}),
	}},
	{Name: "mongodb", Summary: "MongoDB driver", Builds: []ExtensionBuild{
		peclBuild("5.4", "5.4", pecl("mongodb", "1.2.11", "bac347be2277dd64b1b6f414234a6057eccf2d208409ce60973107a41267df49", 786669), []string{"libssl-dev", "libsasl2-dev"}),
		peclBuild("5.5", "5.5", pecl("mongodb", "1.5.5", "a6da3985dd772e3b6c8dde38aa18f3480fba973aaaa41bd4ceb2c6c9c7e4fe3e", 1060017), []string{"libssl-dev", "libsasl2-dev"}),
		peclBuild("5.6", "5.6", pecl("mongodb", "1.7.5", "e48a07618c0ae8be628299991b5f481861c891a22544a2365a63361cc181c379", 1223892), []string{"libssl-dev", "libsasl2-dev"}),
		peclBuild("7.0", "7.0", pecl("mongodb", "1.9.2", "95e832c5d48ae6e947bdc79f35a9f8f0bbd518f4aa00f1cef6c9eafbae02187d", 1287095), []string{"libssl-dev", "libsasl2-dev"}),
		peclBuild("7.1", "7.1", pecl("mongodb", "1.11.1", "838a5050de50d51f959026bd8cec7349d8af37058c0fe07295a0bc960a82d7ef", 1351921), []string{"libssl-dev", "libsasl2-dev"}),
		peclBuild("7.2", "7.3", pecl("mongodb", "1.16.2", "d630cf32a73b6e5e05d2806782d35e06d24b7d5c83cfec08239549e6b6a600b2", 1907341), []string{"libssl-dev", "libsasl2-dev"}),
		peclBuild("7.4", "8.0", pecl("mongodb", "1.20.1", "614e57594918feb621f525e6516d59ce09b78f5172355ba8afb6c2207c1ce900", 2106641), []string{"libssl-dev", "libsasl2-dev"}),
		{From: "8.1", To: "8.1", Packages: []string{"libssl-dev", "libsasl2-dev"}, PECL: []PECLRelease{
			pecl("mongodb", "2.5.10", "59a303f897de8cd865f0704ae35cc07ea7dec5b7f59cc674e0e4a2ca79cc4e12", 2288101),
			pecl("mongodb", "2.5.5", "0eaf84ff709f73183d80597f31ff02937f6aefde01eb895a0aa19334a290cec0", 2277212),
		}},
		{From: "8.2", Packages: []string{"libssl-dev", "libsasl2-dev"}, PECL: []PECLRelease{
			pecl("mongodb", "2.6.0", "9b7bf8089d09014c4a4b25151424f7304a28e4f90975da54d8d1f63cd2653d29", 2315302),
			pecl("mongodb", "2.5.10", "59a303f897de8cd865f0704ae35cc07ea7dec5b7f59cc674e0e4a2ca79cc4e12", 2288101),
			pecl("mongodb", "2.5.5", "0eaf84ff709f73183d80597f31ff02937f6aefde01eb895a0aa19334a290cec0", 2277212),
		}},
	}},
	{Name: "msgpack", Summary: "MessagePack serializer", Builds: []ExtensionBuild{
		peclBuild("7.0", "", pecl("msgpack", "3.0.1", "e30be355ab79aaea4568692fbd6073fd7c7f50ea8d3cf12edce40fc0c921d868", 131263), nil),
	}},
	{Name: "mysql", Summary: "The old MySQL API, removed in PHP 7", Builds: []ExtensionBuild{bundled("5.4", "5.6", []string{"--with-mysql=mysqlnd"})}},
	{Name: "mysqli", Summary: "MySQL and MariaDB", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--with-mysqli=mysqlnd"})}},
	{Name: "oauth", Summary: "OAuth 1.0 consumers and providers", Builds: []ExtensionBuild{
		peclBuild("5.4", "7.0", pecl("oauth", "1.2.3", "86bb5ee37afe672d4532ad784c7f711855c79f0dabf0acacafd5344ab6cf0195", 45531), []string{"libcurl4-openssl-dev"}),
		peclBuild("7.1", "", pecl("oauth", "2.0.10", "1fd5e074dacf5149603493c454b476d69850bec0a71d7ea69a36a00db728a0fb", 79513), []string{"libcurl4-openssl-dev"}),
	}},
	{Name: "odbc", Summary: "ODBC data sources through unixODBC", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--with-unixODBC=/usr"}, "unixodbc-dev")}},
	{Name: "opcache", Summary: "Bytecode cache", Zend: true, Listed: "Zend OPcache", Builds: []ExtensionBuild{
		peclBuild("5.4", "5.4", PECLRelease{Package: "ZendOpcache", Module: "opcache", Version: "7.0.5", SHA256: "c8e4a23bcc78e6280f41b5020eac4825a810d77684d0ce10608bfa5bece9e9c0", Size: 97101}, nil),
		{From: "5.5", To: "8.4", Configure: []string{"--enable-opcache"}, Shared: true},
		{From: "8.5", Builtin: true},
	}},
	{Name: "opentelemetry", Summary: "OpenTelemetry auto-instrumentation", Builds: []ExtensionBuild{
		peclBuild("8.0", "8.0", pecl("opentelemetry", "1.1.3", "8371225bbc4dbd6ba3e966b1588c22c81c6a87fcbece64cd2b3294cc03b2885d", 32071), nil),
		{From: "8.1", PECL: []PECLRelease{
			pecl("opentelemetry", "1.5.0", "796676e071b2c6502c4dbdacccd1a2b29e12bf81d5d514b7ba85ce37de232073", 53570),
			pecl("opentelemetry", "1.4.2", "a355329259f373c5c7327e66310481726cfabac50cb5483eba000bec791d5017", 34310),
		}},
	}},
	{Name: "pcntl", Summary: "Process control, for command-line workers", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--enable-pcntl"})}},
	{Name: "pcov", Summary: "Code coverage for tests", Builds: []ExtensionBuild{
		peclBuild("7.1", "", pecl("pcov", "1.0.12", "23255c8c9335a9636ccb743f5302436a97a582a0bbde9869485be911bbc15da8", 25341), nil),
	}},
	{Name: "pdo_mysql", Summary: "MySQL and MariaDB through PDO", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--with-pdo-mysql=mysqlnd"})}},
	{Name: "pdo_odbc", Summary: "ODBC data sources through PDO", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--with-pdo-odbc=unixODBC,/usr"}, "unixodbc-dev")}},
	{Name: "pdo_pgsql", Summary: "PostgreSQL through PDO", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--with-pdo-pgsql"}, "libpq-dev")}},
	{Name: "pgsql", Summary: "PostgreSQL", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--with-pgsql"}, "libpq-dev")}},
	{Name: "protobuf", Summary: "Protocol Buffers, faster than the PHP library", Builds: []ExtensionBuild{
		peclBuild("5.5", "5.6", pecl("protobuf", "3.12.4", "b8826b730355fd0d30bdc9b698f7297a9db13f8d217361882b3db150bdf43681", 220656), nil),
		peclBuild("7.0", "7.4", pecl("protobuf", "3.24.4", "46a1cfa2e7680e8ad08d0e0aee6d51588502fb7112b6f2e1388f0f4c6ebf1385", 222593), nil),
		peclBuild("8.0", "8.0", pecl("protobuf", "3.25.9", "144e3505bf77534603bd720a80148a6ab296e4d25b3ad446382b5ce78accf449", 222210), nil),
		peclBuild("8.1", "8.1", pecl("protobuf", "4.33.6", "4b1e2d13c2086d647be6b6dd6648101d5ce36d83943834c724b0f399a4ecf836", 492899), nil),
		{From: "8.2", PECL: []PECLRelease{
			pecl("protobuf", "5.37.1", "8c4414723a516875921b6d140048c27f528ddb6bdb1279506acad36c9324f238", 578637),
			pecl("protobuf", "5.37.0", "e22f2710dd60bbdf0083d19ce7e377e22ed0bb6f720a2f688e4e94ab2cfed032", 578636),
			pecl("protobuf", "5.36.2", "f0a17c67de29df0fb0e5215a381df9b155125e1ace6252dd617bf16b4194dd5b", 546033),
		}},
	}},
	{Name: "pspell", Summary: "Spell checking through Aspell", Builds: []ExtensionBuild{
		bundled("5.4", "8.3", []string{"--with-pspell"}, "libpspell-dev"),
		peclBuild("8.4", "", pecl("pspell", "1.0.1", "585441202e3a53e7b5190b38c2f8438d37b53845448d28af5f904cf65c56c02f", 10850), []string{"libpspell-dev"}),
	}},
	{Name: "rdkafka", Summary: "Apache Kafka client", Builds: []ExtensionBuild{
		peclBuild("5.4", "5.5", pecl("rdkafka", "3.0.5", "3c199cc872a32e18f28ff12e90a92612fb6b169432517feb36643e431e468d54", 30235), []string{"librdkafka-dev"}, LibraryNeed{"librdkafka", "0.9.0"}),
		peclBuild("5.6", "5.6", pecl("rdkafka", "4.1.2", "8ae04c240ce810bc08c07ea09f90daf9df72f0dde220df460985945a3ceec7fc", 41443), []string{"librdkafka-dev"}, LibraryNeed{"librdkafka", "0.11.0"}),
		peclBuild("7.0", "", pecl("rdkafka", "6.0.5", "0af6b665c963c8c7d1109cec738034378d9c8863cbf612c0bd3235e519a708f1", 61938), []string{"librdkafka-dev"}, LibraryNeed{"librdkafka", "0.11.0"}),
	}},
	{Name: "redis", Summary: "Redis and Valkey client", Builds: []ExtensionBuild{
		peclBuild("5.4", "5.6", pecl("redis", "4.3.0", "c0f04cec349960a842b60920fb8a433656e2e494eaed6e663397d67102a51ba2", 241883), nil),
		peclBuild("7.0", "7.1", pecl("redis", "5.3.7", "b958166ccda4f40bd17c6998f9e2239021ae644467cd8ad5c15def420aad65b0", 275200), nil),
		peclBuild("7.2", "7.3", pecl("redis", "6.0.2", "01aeccb0e14f897fe56f0509be6e6991ff0ad459f9d34e95e4556d02699b9a03", 365966), nil),
		{From: "7.4", PECL: []PECLRelease{
			pecl("redis", "6.4.0", "d57629a0f312a0b5e6ff7c8b68c57774c743904682ee0e7ac13a2f050cd1a97a", 486128),
			pecl("redis", "6.3.0", "0d5141f634bd1db6c1ddcda053d25ecf2c4fc1c395430d534fd3f8d51dd7f0b5", 399284),
		}},
	}},
	{Name: "shmop", Summary: "Shared memory segments", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--enable-shmop"})}},
	{Name: "snmp", Summary: "SNMP queries", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--with-snmp"}, "libsnmp-dev")}},
	{Name: "soap", Summary: "SOAP clients and servers", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--enable-soap"})}},
	{Name: "sockets", Summary: "Low-level sockets", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--enable-sockets"})}},
	{Name: "sodium", Summary: "Modern cryptography through libsodium", Builds: []ExtensionBuild{
		// The 1.x releases register their module as libsodium. 1.0.7's
		// configure looks for sodium_add, which libsodium has from 1.0.7.
		peclBuild("5.4", "5.6", PECLRelease{Package: "libsodium", Listed: "libsodium", Version: "1.0.7", SHA256: "416af03f284bd56de7d1cf93c777d7dac49a948f859e0d123416beca4d9a6fb1", Size: 170352}, []string{"libsodium-dev"}, LibraryNeed{"libsodium", "1.0.7"}),
		peclBuild("7.0", "7.1", PECLRelease{Package: "libsodium", Module: "sodium", Version: "2.0.23", SHA256: "f8c04533de8e4b48077f65de61b187e195c0919c41d4543e2263604fa0c50379", Size: 28505}, []string{"libsodium-dev"}, LibraryNeed{"libsodium", "1.0.8"}),
		bundled("7.2", "", []string{"--with-sodium"}, "libsodium-dev"),
	}},
	{Name: "ssh2", Summary: "SSH and SFTP through libssh2", Builds: []ExtensionBuild{
		peclBuild("5.4", "5.6", pecl("ssh2", "0.13", "cb2cb8ab840b5b36bcd8a8df06ea4a970a61e4cb3980f3c0ac5c913522e6c1be", 28984), []string{"libssh2-1-dev"}),
		peclBuild("7.0", "7.4", pecl("ssh2", "1.4.1", "7bca5b23f731db9d8ed0aea5db9bb15da8ff133b0fbba96102b82e95da4d8764", 34265), []string{"libssh2-1-dev"}),
		{From: "8.0", Packages: []string{"libssh2-1-dev"}, PECL: []PECLRelease{
			pecl("ssh2", "1.6.1", "2212d8266df54654b282ca681ee9b82f312a776e801b667b288d80f3541741ed", 41544),
			pecl("ssh2", "1.5.0", "a943427fae39a5503c813179018ae6c500323c8c9fb434e1a9a665fb32a4d7b4", 36787),
		}},
	}},
	{Name: "swoole", Summary: "Coroutines and asynchronous servers", Builds: []ExtensionBuild{
		peclBuild("5.4", "5.6", pecl("swoole", "1.10.5", "5c1dc0b82772ca1c352de4ddf20deeb35f06e4c5a01beba5a446d78a1f747bd2", 730797), nil),
		peclBuild("7.0", "7.0", pecl("swoole", "4.3.6", "9253d1cb3ae109e18473efc51d14a99067417c28f4c66b1b0a0cdae5141253f9", 1349407), nil),
		peclBuild("7.1", "7.1", pecl("swoole", "4.5.11", "2d85752ee2b0944399c2901bb22832f196ba3f7ba4262c239d12ed494e2460dd", 1554142), nil),
		peclBuild("7.2", "7.4", pecl("swoole", "4.8.13", "f4b7b856c112b1058985e0b1fca320ec1211299607b363073de9a709628ad32a", 2106874), nil),
		peclBuild("8.0", "8.0", pecl("swoole", "5.1.8", "c365ccd37b1804527064325a0d2641d4bc33fda23c5b4660dd840ac24f333aa8", 2267867), nil, LibraryNeed{"gcc", "8"}),
		peclBuild("8.1", "8.1", pecl("swoole", "6.1.10", "36179c8291beef456a67bcb55500d781c9012024ff4a630bfde830ac4196ae0b", 2419725), nil, LibraryNeed{"gcc", "8"}),
		peclBuild("8.2", "", pecl("swoole", "6.2.3", "21dfa1c4a4a09f4d1cb4b154f7defdc91fbabafc8d44a77f8f618b9742c67304", 2609793), nil, LibraryNeed{"gcc", "8"}),
	}},
	{Name: "sysvmsg", Summary: "System V message queues", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--enable-sysvmsg"})}},
	{Name: "sysvsem", Summary: "System V semaphores", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--enable-sysvsem"})}},
	{Name: "sysvshm", Summary: "System V shared memory", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--enable-sysvshm"})}},
	{Name: "tidy", Summary: "HTML cleaning through Tidy", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--with-tidy"}, "libtidy-dev")}},
	{Name: "timezonedb", Summary: "Current time zone rules, newer than the PHP version's own", Builds: []ExtensionBuild{
		{From: "5.4", PECL: []PECLRelease{
			pecl("timezonedb", "2026.6", "17241d407602c04083b27d469b9c3362558bdac5e62b5940ac3dfdc430686d00", 645547),
			pecl("timezonedb", "2026.5", "affcad3175b7d2d3dde359ca2737addc8c8c95de355c2c73a2bab69bbbc2e012", 645239),
		}},
	}},
	{Name: "uuid", Summary: "UUIDs through libuuid", Builds: []ExtensionBuild{
		peclBuild("5.4", "5.6", pecl("uuid", "1.0.5", "f762c53cfdc408f015384188c174b503a734b59d7be82738b89ec3ffd3e6b8f4", 14946), []string{"uuid-dev"}),
		peclBuild("7.0", "", pecl("uuid", "1.3.0", "b7af055e2c409622f8c5e6242d1c526c00e011a93c39b10ca28040b908da3f37", 17385), []string{"uuid-dev"}),
	}},
	{Name: "xdebug", Summary: "Step debugging and profiling, for development", Zend: true, Builds: []ExtensionBuild{
		peclBuild("5.4", "5.4", pecl("xdebug", "2.4.1", "23c8786e0f5aae67b1e5035972bfff282710fb84c483887cebceb8ef5bbdf8ef", 265542), nil),
		peclBuild("5.5", "5.6", pecl("xdebug", "2.5.5", "72108bf2bc514ee7198e10466a0fedcac3df9bbc5bd26ce2ec2dafab990bf1a4", 279491), nil),
		peclBuild("7.0", "7.0", pecl("xdebug", "2.8.1", "838be3974e2555bbbd796eb57c34840659815f23079417b5042e8b534fe61520", 238177), nil),
		peclBuild("7.1", "7.1", pecl("xdebug", "2.9.8", "f555b6cc58d96c9965af942d22e0f1818b7a477a410c76b1ab0eebe85a762f8a", 245293), nil),
		peclBuild("7.2", "7.4", pecl("xdebug", "3.1.6", "554eca0b4d5b7b93cb2258fab0b0bd84cc8721e74322a2255c14e137cbcad5d2", 232196), nil),
		peclBuild("8.0", "", pecl("xdebug", "3.5.3", "f073de91bea046106abf4d6071c963ea71e58571df6ce58948ceca89d121cb2d", 283968), nil),
	}},
	{Name: "xhprof", Summary: "Hierarchical profiler", Builds: []ExtensionBuild{
		peclBuild("7.0", "", pecl("xhprof", "2.3.10", "251aee99c2726ebc6126e1ff0bb2db6e2d5fd22056aa335e84db9f1055d59d95", 843156), nil),
	}},
	{Name: "xmlrpc", Summary: "XML-RPC, removed from PHP 8", Builds: []ExtensionBuild{bundled("5.4", "7.4", []string{"--with-xmlrpc"})}},
	{Name: "xsl", Summary: "XSL transformations", Builds: []ExtensionBuild{bundled("5.4", "", []string{"--with-xsl"}, "libxslt1-dev")}},
	{Name: "yaml", Summary: "YAML through libyaml", Builds: []ExtensionBuild{
		peclBuild("5.4", "5.6", pecl("yaml", "1.3.2", "5a8ed1b776e099c0dd8615b919ae3d6bc774c4ba04c2609a0f6e3877c72e599a", 37354), []string{"libyaml-dev"}),
		peclBuild("7.0", "7.0", pecl("yaml", "2.0.4", "9786b0386e648f12cc18a038358bd57bee4906e350a2e9ab776d6a5f18fc6680", 39071), []string{"libyaml-dev"}),
		peclBuild("7.1", "", pecl("yaml", "2.3.0", "bc8404807a3a4dc896b310af21a7f8063aa238424ff77f27eb6ffa88b5874b8a", 41819), []string{"libyaml-dev"}),
	}},
	{Name: "zip", Summary: "Zip archives", Builds: []ExtensionBuild{
		bundled("5.4", "7.2", []string{"--enable-zip"}),
		bundled("7.3", "7.3", []string{"--enable-zip", "--with-libzip"}, "zip"),
		bundled("7.4", "", []string{"--with-zip"}, "zip"),
	}},
	{Name: "zstd", Summary: "Zstandard compression", Builds: []ExtensionBuild{
		peclBuild("5.4", "5.6", pecl("zstd", "0.11.0", "5832e1b2d52de9668541e1193b572811232958a42dfda6bdc2c0529359bf552e", 357465), nil),
		{From: "7.0", PECL: []PECLRelease{
			pecl("zstd", "0.19.1", "b280d9e9c146586648b0d4c14720220b9e1aaa1a3083a31ab1665784c90601d0", 572287),
			pecl("zstd", "0.18.0", "223d0f77eb5a5e73cf5e7a0652dd8fde7ffdcc843e7f30eeb3998283dec847b9", 506184),
		}},
	}},
}

// buildFlags are the build options recipes may set, per runtime.
var buildFlags = []Flag{
	{Runtime: PHP, Name: "zts", Summary: "Thread safety, for servers that run PHP in threads"},
	{Runtime: PHP, Name: "debug", Summary: "A debug build, with assertions and symbols; slower"},
	{Runtime: PHP, Name: "argon2", Summary: "Argon2 password hashing", From: "7.2", Packages: []string{"argon2"}},
	{Runtime: Python, Name: "optimizations", Summary: "Profile-guided optimization; faster, and the build takes much longer"},
	{Runtime: Python, Name: "lto", Summary: "Link-time optimization"},
	{Runtime: Python, Name: "debug", Summary: "A debug build, for extension developers"},
	{Runtime: Ruby, Name: "yjit", Summary: "The YJIT just-in-time compiler", From: "3.2", Packages: []string{"rustc"}},
	{Runtime: Ruby, Name: "jemalloc", Summary: "The jemalloc memory allocator", Packages: []string{"libjemalloc-dev"}},
}
