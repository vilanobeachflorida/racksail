package builder

// The tables here, as that of PHP, get the new releases of their lines by
// themselves (catalog/updates). The ones before stay, as recipes may name
// them.

// Node.js releases of every even line from 18 on. Builds unpack the
// project's own binaries, which carry their own OpenSSL and ICU and run from
// any directory, after checking them against the checksums of
// SHASUMS256.txt, which the release keys sign.
var nodeReleases = []Release{
	nodeRelease("18.20.8", true,
		"36a7bf1a76d62ce4badd881ee5974a323c70e1d8d19165732684e145632460d9", 40654544,
		"5467ee62d6af1411d46b6a10e3fb5cacc92734dbcef465fea14e7b90993001c9", 24011112,
		"224e569dbe7b0ea4628ce383d9d482494b57ee040566583f1c54072c86d1116b", 23271188),
	nodeRelease("20.20.2", true,
		"7aeeacdb858299e09a3e0510d4bb8b266923894a9e3ac0058ba89d4ecf4a4cca", 42662736,
		"df770b2a6f130ed8627c9782c988fda9669fa23898329a61a871e32f965e007d", 26169540,
		"73093db209e4e9e09dd7d15a47aeaab1b74833830df03efa5f942a1122c5fa71", 25271160),
	nodeRelease("22.23.3", false,
		"bd97093e1a1e9243338950c174a693a64d4e0926a9c6ce259962bc58d5e96909", 50447060,
		"df450af89261115ef9f9e3830c3eeb2cc9213b63c720b1af623cb5dcbe2e02de", 31001304,
		"a44aeb94849a299b22df10b9e622ec2f605c2183501bc40590705131de7c740f", 30172012),
	nodeRelease("22.24.0", false,
		"96126a642227a60dc2c2b30d8ded771141da9e126903618e6ce2a6ac6d452102", 52372000,
		"d97f6cf3dcda8aac8401ffc168b0e6b6debb387a10816752e40e4bc88de33fa2", 31188248,
		"2c80687029b236cb3db838be270e061391b6cee0bf32ac9aa303a3f15c405152", 30307896),
	nodeRelease("24.22.0", false,
		"41f97cff2c666f1f8293dc5f85c65e8dd605c16b43fd9febd49ede32ee1e0329", 57606320,
		"cc2f601cee82d9a5a233302fe307abc600727035fd7d2c3a3571755989e95008", 32015600,
		"fef00bb4d36e1c50104a9775a10359beee98f162b4104dd12472c75065c6a143", 30943704),
	nodeRelease("24.24.0", false,
		"8ee4652b61182ed3770d20d2d2e3ac9cdab571328ebd3f0289359ae2392fbbdd", 57137784,
		"e18f625c59096773a08eabc889e41a9b44a265478ca3ad36441b66f8216dde17", 32331820,
		"1d72b6c0f94bed300f455af7a57c373b1b899cf6768c51176b336a200db5de31", 31173808),
	nodeRelease("26.12.0", false,
		"ce59f9038dda0e637656fb1c36cf52c07c637922fd81d419dbba2ec129afbd35", 62434260,
		"fd47865ecd6391ebb431fc815e01b9135bf83ded5cf373247e9331e196b7aded", 34060244,
		"fd6cc729fa4448c2ac27c3fca5606019ced63c65a15c152c8df03e0cbce7f4c5", 33037228),
	nodeRelease("26.15.0", false,
		"b41e7fba2d7ecb25d3a6155bb6a4308023ac1df783e05ae078d3e24340235f4b", 63666620,
		"8cca2e7a67e8e7d21ba7929638b18c5ad1c77a3229c1105b687dd1522b7c3fc6", 34798980,
		"9e5b85bcf94d014fa1790a3215f9d72974ad5832fa9f9b9459fa01d415fd30af", 33372680),
	nodeRelease("26.15.1", false,
		"d8c56403ffefb6540335541eb03261a3bb107ada6f4f5798b39890f35556e1f7", 63780520,
		"382e7f8a496c242fcfa2063d23d7904cb5b0629a6cb059e26548f047511e41ae", 34979808,
		"47740c479c839dec174bfffccda8207540211c4d33031759fa168472f2fa6420", 33549536),
}

func nodeRelease(version string, eol bool, srcSHA string, srcSize int64, amdSHA string, amdSize int64, armSHA string, armSize int64) Release {
	base := "https://nodejs.org/dist/v" + version + "/node-v" + version
	return Release{
		Runtime: Node, Version: version, Debian: "trixie", EndOfLife: eol,
		Source: Download{URL: base + ".tar.xz", SHA256: srcSHA, Size: srcSize},
		Binaries: map[string]Download{
			AMD64: {URL: base + "-linux-x64.tar.xz", SHA256: amdSHA, Size: amdSize},
			ARM64: {URL: base + "-linux-arm64.tar.xz", SHA256: armSHA, Size: armSize},
		},
	}
}

// Python releases of every line from 3.9 on, built from the sources on
// python.org in a root of their years: 3.9 and 3.10 with the OpenSSL 1.1 of
// Debian 11, 3.11 and 3.12 on Debian 12, and from 3.13 on Debian 13.
var pythonReleases = []Release{
	pythonRelease("3.9.25", "bullseye", true, "00e07d7c0f2f0cc002432d1ee84d2a40dae404a99303e3f97701c10966c91834", 20183236),
	pythonRelease("3.10.22", "bullseye", false, "c61fe9b1a1a7ec2a0b0388e664187c378a5325a89e3606d220abf5bdfccb2543", 19907500),
	pythonRelease("3.11.17", "bookworm", false, "bfb74ad39efae27cda510f134ab408e00f9992c56851cfc0b1cdb5646da11599", 20352864),
	pythonRelease("3.11.18", "bookworm", false, "9120e0a653868f6e3698d36cdd99e5a58903ec9469e448f21d98f7b16d8fa290", 20351120),
	pythonRelease("3.12.15", "bookworm", false, "c2c4321961fab0fb999d66e0cecf521c2ab3994c7992873ea99e306c1094fd5a", 20829824),
	pythonRelease("3.12.16", "bookworm", false, "b5796915dc45ff745cfb4e990a7e7c93d6f546328a102ce31448d69ebc37575c", 20839652),
	pythonRelease("3.13.16", "trixie", false, "f4b1bfb3c79b5bb11b8d228a12504163b4c0dab4d679828d8f5f26b6cb6ab35d", 23225704),
	pythonRelease("3.13.18", "trixie", false, "abb0102e6d4ae027509bcb82327d9dd85515b44a3ba8ad538cfc5e9847029f68", 23243936),
	pythonRelease("3.14.8", "trixie", false, "c2215904f02b175596dc49351585104f4bc20341e1c47378b26a2c274360ce73", 24130644),
	pythonRelease("3.14.11", "trixie", false, "700b6544c39dab58dcde2d9358e77a3408995aa1bf9fa6eb51105432fe4e6335", 24249692),
	pythonRelease("3.15.0", "trixie", false, "ba4bed1ba346b916890b76d9e320451420aa69f6408997d33c66482eeae3d575", 35688820),
	pythonRelease("3.15.3", "trixie", false, "56662f9aa410e0477977b21dcda5f81884e5e0083c915e7259d2f4ccde4fb1a8", 26246652),
}

func pythonRelease(version, debian string, eol bool, sha256 string, size int64) Release {
	return Release{
		Runtime: Python, Version: version, Debian: debian, EndOfLife: eol,
		Source: Download{URL: "https://www.python.org/ftp/python/" + version + "/Python-" + version + ".tar.xz", SHA256: sha256, Size: size},
	}
}

// Ruby releases of every line from 3.1 on, built from the sources on
// cache.ruby-lang.org, whose checksums its release index lists.
var rubyReleases = []Release{
	rubyRelease("3.1.7", "bookworm", true, "0556acd69f141ddace03fa5dd8d76e7ea0d8f5232edf012429579bcdaab30e7b", 20811481),
	rubyRelease("3.2.11", "bookworm", true, "b3eeabd6636f334531db3ffdc3229eb05e524740e6c84fdc043720573cf2f8b2", 19984344),
	rubyRelease("3.3.12", "bookworm", false, "b06d63beae271933033e27f0a389bc582a009e7845357d44365c39de525a051b", 21489887),
	rubyRelease("3.3.14", "bookworm", false, "d0438ee291b0cacaf97c7a71df4c939d7f3265c8c2d1b8ffe27311f71fc680b0", 21512128),
	rubyRelease("3.4.11", "trixie", false, "5c22be44524312b3d433d68739bcc530633b1da5ef8ba0afa0a37680da17d3de", 22492449),
	rubyRelease("3.4.13", "trixie", false, "d0d3bf3dd8c224a3c3b7ecd816a0f1b2cbcf4f87b5afcbdbe91d3fef177f351a", 22523151),
	rubyRelease("4.0.7", "trixie", false, "911ace20f90d068ca0e4dda6d0e4f0f81e52e52f2dd4f4004c721e253412e82d", 23937964),
	rubyRelease("4.0.10", "trixie", false, "b53eef3371fa5d3e3b74340edcd015f06d5d8853968d4e539a5264fce41ed9f1", 23973483),
}

func rubyRelease(version, debian string, eol bool, sha256 string, size int64) Release {
	return Release{
		Runtime: Ruby, Version: version, Debian: debian, EndOfLife: eol,
		Source: Download{URL: "https://cache.ruby-lang.org/pub/ruby/" + versionLine(version) + "/ruby-" + version + ".tar.gz", SHA256: sha256, Size: size},
	}
}
