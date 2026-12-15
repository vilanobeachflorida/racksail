package installer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/debian"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/packaging/motd"
)

// Suite is the Debian release Racksail installs.
const Suite = debian.Release

// Mirrors are tried in order after the one the answers name, if any:
// Debian's own content delivery network first, then its main archive. They
// are reached over HTTPS, so the installer can ask each whether it answers
// before it installs from it; apt checks what it downloads against Debian's
// keys either way.
var Mirrors = []string{"https://deb.debian.org/debian", "https://ftp.debian.org/debian"}

// SecurityMirror is where security updates come from.
const SecurityMirror = "https://deb.debian.org/debian-security"

// InstalledBinary is where an installed server keeps racksail, as the
// install script and the installer image do.
const InstalledBinary = "/usr/local/bin/racksail"

// Options describe the machine the installer runs on.
type Options struct {
	// Arch is amd64 or arm64.
	Arch string
	// UEFI says the installer image booted with UEFI.
	UEFI bool
	// Source is the installer's own racksail executable, copied onto the
	// new system.
	Source string
	// Firmware are the non-free firmware and microcode packages the new
	// system gets, from FirmwarePackages on the installer's firmware
	// image, so hardware that needed them to install keeps working after
	// the reboot.
	Firmware []string
	// Consoles are the kernel consoles the installer image was started
	// with, from KernelConsoles, which the new system keeps: a server
	// installed over its serial console can still be reached there.
	Consoles []string
	// BasicGraphics says the installer image was started with nomodeset,
	// as its basic graphics entry starts it, from KernelBasicGraphics,
	// which the new system keeps: a screen that stays black without it
	// for the installer does for the new system too.
	BasicGraphics bool
	// AbsentPorts are the serial ports among Consoles the machine has no
	// UART at, from AbsentSerialPorts, which the new system's GRUB isn't
	// set up on (grubSerial).
	AbsentPorts []string
	// MemoryBytes is the machine's memory, which the new system's
	// connection tracking table is sized to.
	MemoryBytes int64
}

// kernelConsole is a console= value the new system may keep: a screen,
// a serial port with its optional speed, parity, bits and flow control,
// or a hypervisor's console.
var kernelConsole = lazyregexp.New(`^(tty[0-9]{0,2}|ttyS[0-9]{1,2}|ttyAMA[0-9]{1,2}|hvc[0-9]{1,2})(,[0-9]{1,7}[noe]?[5-8]?r?)?$`)

// KernelConsoles returns the console= values of a kernel command line, in
// their order, which decides where the boot's messages go: the last one.
// Values that aren't plainly a console are left out.
func KernelConsoles(cmdline string) []string {
	var out []string
	for _, field := range strings.Fields(cmdline) {
		v, ok := strings.CutPrefix(field, "console=")
		if !ok || !kernelConsole.MatchString(v) {
			continue
		}
		out = slices.DeleteFunc(out, func(have string) bool { return have == v })
		out = append(out, v)
	}
	return out
}

// KernelBasicGraphics reports whether a kernel command line has
// nomodeset, which keeps the kernel to drawing on the screen the way the
// firmware set it up.
func KernelBasicGraphics(cmdline string) bool {
	return slices.Contains(strings.Fields(cmdline), "nomodeset")
}

// AbsentSerialPorts returns the serial ports among consoles, such as the
// ttyS0 every entry of the installer image's boot menu names, that the
// machine has no UART at: the kernel has no such port, or says in its
// type that it found nothing there (0, its PORT_UNKNOWN). A port whose
// type can't be read otherwise isn't taken to be absent.
func AbsentSerialPorts(ctx context.Context, files system.Files, consoles []string) []string {
	var out []string
	for _, c := range consoles {
		port, _, _ := strings.Cut(c, ",")
		if !strings.HasPrefix(port, "ttyS") || slices.Contains(out, port) {
			continue
		}
		typ, err := files.ReadFile(ctx, "/sys/class/tty/"+port+"/type", 64)
		if errors.Is(err, system.ErrNotFound) || err == nil && strings.TrimSpace(string(typ)) == "0" {
			out = append(out, port)
		}
	}
	return out
}

// grubConsolesPath is where the new system's GRUB finds what to start the
// kernel with past Debian's own settings; update-grub reads it after
// /etc/default/grub.
const grubConsolesPath = "/etc/default/grub.d/racksail-consoles.cfg"

// grubSerialPath is a script grub-mkconfig runs after 00_header, which
// sets GRUB's terminals up, for what it adds to them.
const grubSerialPath = "/etc/grub.d/01_racksail-serial"

// grubConsoles renders the GRUB settings that start the new system's
// kernel on the consoles the installer image had, and with nomodeset when
// the image was started with it; nil when there is neither.
func grubConsoles(opts Options) []byte {
	var params []string
	for _, c := range opts.Consoles {
		params = append(params, "console="+c)
	}
	if opts.BasicGraphics {
		params = append(params, "nomodeset")
	}
	if len(params) == 0 {
		return nil
	}
	return fmt.Appendf(nil, "# Written by the Racksail installer: the consoles the installer image was\n"+
		"# started with, so the server shows its boot and a login prompt there too,\n"+
		"# and the basic graphics it was started with, if it was.\n"+
		"GRUB_CMDLINE_LINUX=\"$GRUB_CMDLINE_LINUX %s\"\n", strings.Join(params, " "))
}

// grubSerial renders the script that has GRUB's menu on the first serial
// port among the consoles too, as the installer image's own menu is, of
// those the machine has: grub-mkconfig's own serial settings set the port
// up whether or not the machine has it, and GRUB shows the error of a
// serial command that fails on every boot, even one whose failure the
// script guards against, as it does in case the port goes. Arm servers
// show the firmware's console on their serial port, which GRUB's console
// already reaches. nil when no console is a serial port GRUB drives that
// the machine has.
func grubSerial(opts Options) []byte {
	for _, c := range opts.Consoles {
		port, settings, _ := strings.Cut(c, ",")
		unit, ok := strings.CutPrefix(port, "ttyS")
		if !ok || slices.Contains(opts.AbsentPorts, port) {
			continue
		}
		speed := settings
		if i := strings.IndexFunc(settings, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
			speed = settings[:i]
		}
		if speed == "" {
			speed = "115200"
		}
		return fmt.Appendf(nil, "#!/bin/sh\n"+
			"# Written by the Racksail installer: GRUB's menu on the serial console the\n"+
			"# installer image was started on too, when the machine has the port.\n"+
			"cat <<'EOF'\n"+
			"if serial --unit=%s --speed=%s; then\n"+
			"\tterminal_input --append serial\n"+
			"\tterminal_output --append serial\n"+
			"fi\n"+
			"EOF\n", unit, speed)
	}
	return nil
}

// firmwareByDriver names the package of Debian's non-free-firmware area
// that each kernel driver loads its firmware from, for the drivers servers
// have. Drivers whose devices keep their firmware in flash need none.
var firmwareByDriver = map[string]string{
	"bnx2": "firmware-bnx2", "bnx2x": "firmware-bnx2x",
	"tg3": "firmware-misc-nonfree", "cxgb4": "firmware-misc-nonfree", "liquidio": "firmware-misc-nonfree", "hfi1": "firmware-misc-nonfree",
	"ice": "firmware-intel-misc", "i915": "firmware-intel-graphics", "xe": "firmware-intel-graphics",
	"r8169": "firmware-realtek", "r8152": "firmware-realtek", "rtw88_pci": "firmware-realtek", "rtw89_pci": "firmware-realtek",
	"qla2xxx": "firmware-qlogic", "qed": "firmware-qlogic", "qede": "firmware-qlogic", "qlcnic": "firmware-qlogic", "qla4xxx": "firmware-qlogic",
	"nfp": "firmware-netronome", "amdgpu": "firmware-amd-graphics", "radeon": "firmware-amd-graphics", "nouveau": "firmware-nvidia-graphics",
	"iwlwifi": "firmware-iwlwifi", "ath10k_pci": "firmware-atheros", "ath11k_pci": "firmware-atheros", "ath12k": "firmware-atheros",
	"mt7921e": "firmware-mediatek", "brcmfmac": "firmware-brcm80211",
}

// FirmwarePackages works out which non-free firmware the machine needs from
// the drivers its devices use, which the firmware image loaded with its own
// copy of the firmware, and its processor's microcode updates.
func FirmwarePackages(facts system.MachineFacts) []string {
	var out []string
	for _, d := range facts.PCI {
		if pkg, ok := firmwareByDriver[d.Driver]; ok && !slices.Contains(out, pkg) {
			out = append(out, pkg)
		}
	}
	slices.Sort(out)
	if facts.Arch == "amd64" || facts.Arch == "" {
		switch facts.CPU.Vendor {
		case "GenuineIntel":
			out = append(out, "intel-microcode")
		case "AuthenticAMD":
			out = append(out, "amd64-microcode")
		}
	}
	return out
}

// Packages are installed with Debian's important ones: a kernel, Btrfs,
// what boots the system with Secure Boot, the network, SSH and the console.
func Packages(arch string) []string {
	out := []string{
		"linux-image-" + arch, "initramfs-tools", "btrfs-progs", "dosfstools",
		"systemd-resolved", system.TimeSyncPackage, system.ZramPackage, "openssh-server", "sudo", "ca-certificates",
		"locales", "console-setup", "keyboard-configuration", "zstd", "efibootmgr", "shim-signed",
	}
	if arch == "arm64" {
		return append(out, "grub-efi-arm64", "grub-efi-arm64-signed")
	}
	return append(out, "grub-efi-amd64", "grub-efi-amd64-signed", "grub-pc-bin")
}

// DebianPackages are all the packages an installation may get on an
// architecture, by the component of Debian's archive they come from.
// packaging/debcheck checks that Debian has them.
func DebianPackages(arch string) map[string][]string {
	firmware := slices.Compact(slices.Sorted(maps.Values(firmwareByDriver)))
	if arch == "amd64" {
		firmware = append(firmware, "intel-microcode", "amd64-microcode")
	}
	return map[string][]string{debian.Main: Packages(arch), debian.Firmware: firmware}
}

// mirrors lists the mirrors to try, the answers' own first.
func mirrors(a *Answers) []string {
	out := []string{}
	if a.Mirror != "" {
		out = append(out, strings.TrimSuffix(a.Mirror, "/"))
	}
	for _, m := range Mirrors {
		if !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return out
}

// Network renders the installed system's systemd-networkd files from the
// network answer.
// The files are named after agent.UplinkPrefix rather than the network
// module's own 50-racksail-*, which ApplyNetworkConfig replaces wholesale:
// the module takes over from them once it configures the port, the way it
// does from any other configuration it finds.
func (n Network) Render() (map[string][]byte, error) {
	files, err := n.render()
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(files))
	for name, data := range files {
		if _, rest, ok := bytes.Cut(data, []byte("\n")); ok && bytes.HasPrefix(data, []byte("# Managed by Racksail")) {
			data = append([]byte(uplinkHeader), rest...)
		}
		out[agent.UplinkPrefix+strings.TrimPrefix(name, "50-racksail-")] = data
	}
	return out, nil
}

// uplinkHeader heads the installer's network files, which nothing rewrites
// on its own.
const uplinkHeader = "# Written by the Racksail installer. The network module takes this port over once it\n" +
	"# configures it; the Network entry of the console's menu changes it until then.\n"

func (n Network) render() (map[string][]byte, error) {
	uplink := system.NetworkFile{Name: "uplink", MatchName: "e*"}
	switch {
	case strings.Count(n.Interface, ":") == 5:
		uplink.MatchName, uplink.MatchMAC = "", strings.ToLower(n.Interface)
	case n.Interface != "":
		uplink.MatchName = n.Interface
	}
	addressed := &uplink
	cfg := system.NetworkConfig{}
	var vlan system.NetworkFile
	if n.VLAN > 0 {
		name := "vlan" + strconv.Itoa(n.VLAN)
		cfg.NetDevs = append(cfg.NetDevs, system.NetDev{Name: name, Kind: "vlan", VLANID: n.VLAN})
		uplink.VLANs = []string{name}
		uplink.DHCP = "no"
		accept := false
		uplink.IPv6AcceptRA = &accept
		vlan = system.NetworkFile{Name: name, MatchName: name}
		addressed = &vlan
	}
	switch n.Mode {
	case "static":
		addressed.Addresses = append(addressed.Addresses, n.Address)
		addressed.Gateways = append(addressed.Gateways, n.Gateway)
		addressed.DHCP = "no"
	default:
		addressed.DHCP = "ipv4"
	}
	addressed.DNS = slices.Clone(n.DNS)
	v6 := n.IPv6
	if v6 == nil {
		v6 = &IPv6{Mode: "auto"}
	}
	accept := v6.Mode == "auto"
	addressed.IPv6AcceptRA = &accept
	if v6.Mode == "static" {
		addressed.Addresses = append(addressed.Addresses, v6.Address)
		if v6.Gateway != "" {
			addressed.Gateways = append(addressed.Gateways, v6.Gateway)
		}
	}
	if v6.Mode == "auto" && addressed.DHCP == "ipv4" {
		addressed.DHCP = "yes"
	}
	cfg.Networks = append(cfg.Networks, uplink)
	if n.VLAN > 0 {
		cfg.Networks = append(cfg.Networks, vlan)
	}
	return cfg.Render()
}

// settingsFile renders racksail.toml for a new server: only what the
// answers chose, everything else at its default.
func settingsFile(a *Answers) []byte {
	var b bytes.Buffer
	b.WriteString("# Racksail's settings. The installer wrote the update channel; anything\n# left out keeps its default, and the panel's settings change the rest.\n")
	channel := a.Channel
	if channel == "" {
		channel = defaultChannel(updates.Build().Channel)
	}
	fmt.Fprintf(&b, "\n[updates]\nchannel = %q\n", channel)
	return b.Bytes()
}

// defaultChannel is the update channel of a server whose answers don't
// choose one: the channel of the release that installs it, so a server
// installed from a nightly or beta build keeps getting those, and stable
// for a build that isn't a release.
func defaultChannel(build string) string {
	if build == "beta" || build == "nightly" {
		return build
	}
	return "stable"
}

// sysusers and tmpfiles render what the convert plan creates as systemd's
// own files, so the installed system makes the same users and directories.
func sysusersAndTmpfiles() (users, dirs []byte, err error) {
	steps, err := ConvertSteps(&Answers{Format: 1, Mode: ModeConvert}, InstalledBinary)
	if err != nil {
		return nil, nil, err
	}
	var u, d bytes.Buffer
	u.WriteString("# Racksail's system users, written by the installer.\n")
	d.WriteString("# Racksail's directories, written by the installer.\n")
	for _, s := range steps {
		for _, op := range s.Ops {
			switch in := op.Input.(type) {
			case agent.EnsureUserInput:
				fmt.Fprintf(&u, "u %s - %q %s /usr/sbin/nologin\n", in.Name, in.Comment, in.Home)
			case agent.EnsureDirInput:
				user, group := in.Owner.User, in.Owner.Group
				if user == "" {
					user = "root"
				}
				if group == "" {
					group = user
				}
				fmt.Fprintf(&d, "d %s %04o %s %s -\n", in.Path, uint32(in.Mode), user, group)
			}
		}
	}
	return u.Bytes(), d.Bytes(), nil
}

// enabledUnits start at boot on an installed server.
var enabledUnits = []string{
	"systemd-networkd.service", "systemd-resolved.service", "systemd-timesyncd.service", "ssh.service",
	AgentUnit, PanelSocket, AddonsSocket, PanelUnit, EdgeSocket,
}

// handoverPath is where the panel finds its first admin, and restorePath
// where the backups module finds the backup a restore brings back.
var (
	handoverPath = path.Join(system.StateDir, BootstrapFile)
	restorePath  = path.Join(system.StateDir, RestoreFile)
)

// InstallSteps plans an install or a restore onto the disks of a machine
// whose disks are inv. A restore installs the same system and leaves where
// the backups are for the backups module, which restores the old server's
// panel from them once the new one starts.
func InstallSteps(a *Answers, inv []system.Disk, opts Options) ([]Step, error) {
	if a.Mode != ModeInstall && a.Mode != ModeRestore {
		return nil, fmt.Errorf("InstallSteps plans installs and restores, not %s", a.Mode)
	}
	if err := cleanSource(opts.Source); err != nil {
		return nil, err
	}
	layout, err := PlanLayout(a.Disks, inv, opts.Arch)
	if err != nil {
		return nil, err
	}
	// The steps are titled in the installed system's language, which the
	// installer's screens speak too.
	w := WordsFor(a.Locale)
	var steps []Step
	if !layout.KeepData {
		var ops []agent.Step
		for _, d := range layout.Disks {
			// The new partitions start where an earlier install's did, so
			// the filesystems on the old ones are erased first: mkfs would
			// otherwise find them again and refuse.
			if found, ok := system.FindDevice(inv, "/dev/"+d.Name); ok {
				for _, p := range found.Disk.Partitions {
					if p.FSType != "" {
						ops = append(ops, agent.WipeDevice.Titled("Erase "+p.Path, agent.DeviceInput{Device: p.Path}))
					}
				}
			}
			ops = append(ops,
				agent.WipeDevice.Titled("Erase "+d.Device, agent.DeviceInput{Device: "/dev/" + d.Name}),
				agent.PartitionDisk.Titled("Partition "+d.Device, agent.PartitionInput{Disk: d.Name, Partitions: d.Partitions}))
		}
		steps = append(steps, Step{Title: w.T("installer.step.partition"), Ops: ops})
	}
	var formats []agent.Step
	for _, esp := range layout.ESPs() {
		formats = append(formats, agent.FormatDevice.Titled("Format "+esp, agent.FormatInput{Spec: system.FormatSpec{Type: "vfat", Devices: []string{esp}, Label: system.ESPLabel}}))
	}
	if !layout.KeepData {
		formats = append(formats, agent.FormatDevice.Titled("Create the system's Btrfs filesystem", agent.FormatInput{Spec: layout.Root}))
	}
	steps = append(steps, Step{Title: w.T("installer.step.filesystems"), Ops: formats})
	esp := ""
	if esps := layout.ESPs(); len(esps) > 0 {
		esp = esps[0]
	}
	steps = append(steps, Step{Title: w.T("installer.step.subvolumes"), Ops: []agent.Step{
		agent.PrepareInstallTarget.Step(agent.InstallTargetInput{Devices: layout.Root.Devices, ESP: esp, Subvolumes: layout.Subvolumes, KeepData: layout.KeepData}),
	}})
	bootstrap := agent.BootstrapInput{Suite: Suite, Arch: opts.Arch, Mirrors: mirrors(a), SecurityMirror: SecurityMirror, Packages: Packages(opts.Arch)}
	if len(opts.Firmware) > 0 {
		bootstrap.Components = []string{debian.Firmware}
		bootstrap.Packages = append(bootstrap.Packages, opts.Firmware...)
	}
	steps = append(steps, Step{Title: w.T("installer.step.debian"), Ops: []agent.Step{agent.BootstrapDebian.Step(bootstrap)}})
	files, err := systemFiles(a, opts.MemoryBytes)
	if err != nil {
		return nil, err
	}
	if consoles := grubConsoles(opts); consoles != nil {
		files = append(files, agent.TargetFile{Path: grubConsolesPath, Content: consoles, Mode: 0o644})
	}
	if serial := grubSerial(opts); serial != nil {
		files = append(files, agent.TargetFile{Path: grubSerialPath, Content: serial, Mode: 0o755})
	}
	steps = append(steps, Step{Title: w.T("installer.step.configure"), Ops: []agent.Step{
		agent.WriteTargetFstab.Step(agent.TargetFstabInput{Device: layout.Root.Devices[0], ESP: esp, Subvolumes: layout.Subvolumes}),
		agent.WriteTargetFiles.Step(agent.TargetFilesInput{Files: files}),
	}})
	setup := agent.SystemSetupInput{
		Binary: InstalledBinary, Source: opts.Source, Enable: enabledUnits,
		Admin: agent.TargetAdmin{Username: a.Account.Username, PasswordHash: a.Account.PasswordHash, SSHKeys: a.Account.SSHKeys},
	}
	if _, ok, err := AdminHandover(a); err != nil {
		return nil, err
	} else if ok {
		setup.Handovers = append(setup.Handovers, handoverPath)
	}
	if a.Mode == ModeRestore {
		setup.Handovers = append(setup.Handovers, restorePath)
	}
	steps = append(steps, Step{Title: w.T("installer.step.racksail"), Ops: []agent.Step{agent.SetUpInstalledSystem.Step(setup)}})
	steps = append(steps, Step{Title: w.T("installer.step.bootloader"), Ops: []agent.Step{
		agent.InstallBootloader.Step(agent.BootloaderInput{Arch: opts.Arch, ESPs: layout.ESPs(), BIOSDisks: layout.BIOSDisks(), UEFI: opts.UEFI}),
	}})
	steps = append(steps, Step{Title: w.T("installer.step.unmount"), Ops: []agent.Step{agent.ReleaseInstallTarget.Step(agent.Empty{})}})
	return steps, nil
}

func cleanSource(p string) error {
	if !path.IsAbs(p) || path.Clean(p) != p {
		return fmt.Errorf("the installer's own executable %q must be an absolute path", p)
	}
	return nil
}

// tuningFiles are Racksail's kernel and network defaults and the clock's
// settings, as agent.ApplyKernelDefaults and agent.ConfigureTimeSync write
// them on a running server, for the new system to take from its first
// boot. Its time zone stays UTC, which tzdata picks when nothing is asked.
func tuningFiles(memoryBytes int64) ([]agent.TargetFile, error) {
	sysctl, err := system.RenderSysctl(system.KernelDefaults(memoryBytes, true))
	if err != nil {
		return nil, err
	}
	modules, err := system.RenderModulesLoad(system.KernelModules)
	if err != nil {
		return nil, err
	}
	zram, err := system.ZramConfig{}.Render()
	if err != nil {
		return nil, err
	}
	timesync, err := system.TimeSync{}.Render()
	if err != nil {
		return nil, err
	}
	return []agent.TargetFile{
		{Path: system.KernelSysctlFile, Content: sysctl, Mode: 0o644},
		{Path: system.ModulesLoadFile, Content: modules, Mode: 0o644},
		{Path: system.ZramGeneratorFile, Content: zram, Mode: 0o644},
		{Path: system.TimesyncdDropIn, Content: timesync, Mode: 0o644},
	}, nil
}

// systemFiles renders the configuration files of the installed system.
func systemFiles(a *Answers, memoryBytes int64) ([]agent.TargetFile, error) {
	fqdn := a.Hostname
	if fqdn == "" {
		fqdn = "racksail"
	}
	short, _, _ := strings.Cut(fqdn, ".")
	files := []agent.TargetFile{
		{Path: "/etc/hostname", Content: []byte(short + "\n"), Mode: 0o644},
		{Path: "/etc/hosts", Content: system.Hosts(fqdn), Mode: 0o644},
		{Path: system.ConfigFile, Content: settingsFile(a), Mode: 0o644},
	}
	network, err := a.Network.Render()
	if err != nil {
		return nil, fmt.Errorf("the network answer: %w", err)
	}
	names := make([]string, 0, len(network))
	for name := range network {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		files = append(files, agent.TargetFile{Path: path.Join(system.NetworkdDir, name), Content: network[name], Mode: 0o644})
	}
	users, dirs, err := sysusersAndTmpfiles()
	if err != nil {
		return nil, err
	}
	files = append(files,
		agent.TargetFile{Path: "/usr/lib/sysusers.d/racksail.conf", Content: users, Mode: 0o644},
		agent.TargetFile{Path: "/usr/lib/tmpfiles.d/racksail.conf", Content: dirs, Mode: 0o644})
	units, err := Units(InstalledBinary)
	if err != nil {
		return nil, err
	}
	for _, name := range UnitNames() {
		files = append(files, agent.TargetFile{Path: path.Join(system.UnitDir, name), Content: units[name], Mode: 0o644})
	}
	locale := a.Locale
	if locale == "" {
		locale = "en-US"
	}
	lang := strings.ReplaceAll(locale, "-", "_") + ".UTF-8"
	files = append(files,
		agent.TargetFile{Path: "/etc/locale.gen", Content: []byte(lang + " UTF-8\n"), Mode: 0o644},
		agent.TargetFile{Path: "/etc/default/locale", Content: []byte("LANG=" + lang + "\n"), Mode: 0o644},
	)
	if a.Keyboard != "" {
		layout, variant, _ := strings.Cut(a.Keyboard, "-")
		kb := fmt.Sprintf("XKBMODEL=\"pc105\"\nXKBLAYOUT=%q\nXKBVARIANT=%q\nXKBOPTIONS=\"\"\nBACKSPACE=\"guess\"\n", layout, variant)
		files = append(files, agent.TargetFile{Path: "/etc/default/keyboard", Content: []byte(kb), Mode: 0o644})
	}
	tuning, err := tuningFiles(memoryBytes)
	if err != nil {
		return nil, err
	}
	files = append(files, tuning...)
	// The server's screen and SSH logins show Racksail's status.
	files = append(files,
		agent.TargetFile{Path: motd.Path, Content: motd.Script, Mode: 0o755},
		agent.TargetFile{Path: motd.ConsoleDropInPath, Content: motd.ConsoleDropIn(InstalledBinary), Mode: 0o644})
	if step, ok, err := AdminHandover(a); err != nil {
		return nil, err
	} else if ok {
		// The handover is written by the step the convert plan uses; here
		// it goes into the new system, and SetUpInstalledSystem gives it
		// to the panel's user.
		in := step.Input.(agent.WriteFileInput)
		files = append(files, agent.TargetFile{Path: in.Path, Content: in.Content, Mode: 0o600})
	}
	if a.Mode == ModeRestore {
		data, err := a.Restore.Handover()
		if err != nil {
			return nil, err
		}
		files = append(files, agent.TargetFile{Path: restorePath, Content: data, Mode: 0o600})
	}
	return files, nil
}

// ReleaseTarget unmounts whatever a failed install left mounted below the
// target, so the install can be tried again from its first step.
func ReleaseTarget(ctx context.Context, c agent.Client) error {
	_, err := agent.ReleaseInstallTarget.Call(ctx, c, agent.Empty{}, agent.CallOptions{})
	return err
}

// RunSteps runs planned steps through the agent client, reporting each as
// it starts. The installer image's client runs in the installer's own
// process, which is what the install's local operations need.
func RunSteps(ctx context.Context, c agent.Client, steps []Step, progress func(i int, s Step)) error {
	for i, s := range steps {
		if progress != nil {
			progress(i, s)
		}
		if _, err := agent.Execute(ctx, c, s.Ops, agent.CallOptions{}, nil); err != nil {
			return &StepError{Index: i, Title: s.Title, Err: err}
		}
	}
	return nil
}

// StepError says which step of an install failed.
type StepError struct {
	Index int
	Title string
	Err   error
}

func (e *StepError) Error() string { return e.Title + ": " + e.Err.Error() }
func (e *StepError) Unwrap() error { return e.Err }

// Explain says what a failed install means for the person installing and
// what to try, in plain words.
func Explain(w Words, err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "none of the Debian mirrors answered"):
		return w.T("installer.explain.mirrors")
	case strings.Contains(msg, "holds the running system"), strings.Contains(msg, "is mounted"), strings.Contains(msg, "in use by"):
		return w.T("installer.explain.disk_in_use")
	case strings.Contains(msg, "doesn't fit"):
		return w.T("installer.explain.too_small")
	case strings.Contains(msg, "grub-install"), strings.Contains(msg, "update-grub"):
		return w.T("installer.explain.bootloader")
	}
	var se *StepError
	if errors.As(err, &se) {
		return w.T("installer.explain.step", "step", se.Title)
	}
	return w.T("installer.explain.install")
}

// PinUplink settles which port a static address or a VLAN goes on when the
// answers name none: the first Ethernet port with a carrier, else the first
// one, matched by its MAC address. Matching every port instead would give
// each port of a multi-port server the same address and gateway.
func PinUplink(a *Answers, ifaces []system.Interface) error {
	n := &a.Network
	if n.Interface != "" || (n.Mode != "static" && n.VLAN == 0) {
		return nil
	}
	var first *system.Interface
	for i := range ifaces {
		ifc := &ifaces[i]
		if ifc.Type != "ether" || ifc.MAC == "" || ifc.Master != "" {
			continue
		}
		if ifc.Carrier {
			n.Interface = strings.ToLower(ifc.MAC)
			return nil
		}
		if first == nil {
			first = ifc
		}
	}
	if first == nil {
		return errors.New("this server has no Ethernet port for the network answer; name one in network.interface")
	}
	n.Interface = strings.ToLower(first.MAC)
	return nil
}
