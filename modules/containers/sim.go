package containers

import "github.com/vilanobeachflorida/racksail/internal/system/sim"

// The simulated server's Podman ships the socket and the service that
// start it, as Debian's package does.
func init() {
	sim.RegisterPackage("podman", sim.PackageInfo{
		Version: "5.4.2+ds1-2", DownloadBytes: 14 << 20, InstalledBytes: 50 << 20,
		Units: []string{"podman.socket", "podman.service"},
	})
	sim.RegisterPackage("uidmap", sim.PackageInfo{Version: "1:4.17.4-2", DownloadBytes: 30 << 10, InstalledBytes: 120 << 10})
	sim.RegisterPackage("passt", sim.PackageInfo{Version: "0.0~git20250503.587980c-2", DownloadBytes: 200 << 10, InstalledBytes: 700 << 10})
	sim.RegisterPackage("dbus-user-session", sim.PackageInfo{Version: "1.16.2-2", DownloadBytes: 100 << 10, InstalledBytes: 300 << 10})
	sim.RegisterPackage("systemd-container", sim.PackageInfo{Version: "257.8-1", DownloadBytes: 500 << 10, InstalledBytes: 2 << 20, Units: []string{"systemd-machined.service"}})
}
