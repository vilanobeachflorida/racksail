// Package installer turns a machine into a Racksail server.
//
// The same engine serves three ways in: the installer image's terminal UI,
// its browser mode protected by a one-time code, and an unattended answers
// file. All of them produce Answers, validated against
// spec/schemas/answers.schema.json, which say how to set up the network,
// which disks to use and who the admin is.
//
// Converting an existing Debian 13 install runs ConvertSteps through the
// agent: system users, directories, the configuration file and Racksail's
// own systemd units, rendered by Units.
//
// Installing onto empty disks runs from the installer image (OnImage).
// PlanLayout turns the chosen disks into GPT partitions (a BIOS boot
// partition on amd64, an EFI system partition and the root) and one Btrfs
// filesystem with the subvolume layout of system.SystemSubvolumes;
// InstallSteps plans the rest: bootstrapping Debian with mmdebstrap from the
// first mirror that answers, or the next when one fails partway, writing the
// new system's files, users and units, and installing GRUB. The steps are the agent's local operations,
// which only reach below system.InstallTarget, and RunSteps carries them out
// in the installer's own process. A reinstall that keeps data reuses the
// partitions and keeps the data subvolumes; Existing says what the disks
// hold before anything is erased.
//
// FindAnswers looks for an unattended install's answers on a volume labelled
// RACKSAIL or at the URL of the racksail.answers kernel parameter, and
// ExportLog leaves a failed install's log on a USB stick. SimulatedImage
// carries out the same installs on a simulated machine.
//
// GatherStatus reads what the server's console and its SSH login message
// show: the panel's addresses, with QRCode for the console, and whether
// Racksail's services run. Console carries out what the console's menu does
// for an admin of the server, and Requests carries what it asks of the
// panel, such as a sign-in link, through files in the panel's state.
//
// The terminal installer and the console's screens are in package tui, the
// browser mode in package browser, and the setup wizard's operations, which
// the panel serves after the first boot, in package setupapi.
package installer
