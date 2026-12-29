package ai

import (
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/vendorkey"
)

// The simulated server installs the programs of assistant terminals from
// their vendors' repositories, signed with a key of its own, and runs a
// stand-in for them, which signs nobody in anywhere.
func init() {
	for _, p := range terminalPrograms {
		sim.RegisterDownload(p.Key.URL, vendorkey.Simulated().Armored())
	}
	sim.RegisterPackage("claude-code", sim.PackageInfo{
		Version: "2.1.352-1", Origin: "downloads.claude.ai", DownloadBytes: 164429632, InstalledBytes: 312420 << 10,
	})
}
