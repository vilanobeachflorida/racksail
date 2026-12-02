package system

import "context"

// Where the racksail executable is installed: by its Debian package in
// /usr/bin, and by the installer, install.sh and the cloud images, which
// run install.sh, in /usr/local/bin. A server has it in one of them, never
// both, and what runs it, such as sites' wake proxies and accounts'
// shells, runs it from there.
const (
	PackagedRacksail  = "/usr/bin/racksail"
	InstalledRacksail = "/usr/local/bin/racksail"
)

// RacksailBinaries are both places, the package's first.
var RacksailBinaries = []string{PackagedRacksail, InstalledRacksail}

// FindRacksail returns where the racksail executable is on a machine, or
// "" when it is in neither place.
func FindRacksail(ctx context.Context, files Files) string {
	for _, p := range RacksailBinaries {
		if info, err := files.Stat(ctx, p); err == nil && info.Mode.IsRegular() {
			return p
		}
	}
	return ""
}

// Racksail returns where the racksail executable is on the machine the
// facts describe: where the agent found it, or where the installer puts
// it when the facts don't say, as an agent from before they did.
func (f MachineFacts) Racksail() string {
	if f.RacksailBinary != "" {
		return f.RacksailBinary
	}
	return InstalledRacksail
}
