package security

import (
	"fmt"
	"strings"
)

// ClamAV's configuration is rendered whole, by the agent, from the
// module's settings, so neither Debian's own defaults nor anything the
// panel sends decides what the scanner follows, how large a file it reads
// or what it runs.

// clamdConf is where the scanner reads its settings.
const clamdConf = clamavConfDir + "/clamd.conf"

// freshclamConf is where the signature updater reads its settings.
const freshclamConf = clamavConfDir + "/freshclam.conf"

// header starts every file the module writes.
const header = "# Written by Racksail from the security module's settings. Changes made here are replaced.\n"

// renderClamd renders clamd.conf. The scanner follows no symbolic link,
// so a link in an account's folder can't make it read another's, and it
// listens only on its local socket, which root's clamdscan reaches.
func renderClamd(in ClamConfigInput) []byte {
	var b strings.Builder
	b.WriteString(header)
	line := func(k string, v any) { fmt.Fprintf(&b, "%s %v\n", k, v) }
	line("LocalSocket", "/run/clamav/clamd.ctl")
	line("FixStaleSocket", "true")
	line("LocalSocketGroup", "clamav")
	line("LocalSocketMode", "660")
	line("User", "clamav")
	line("DatabaseDirectory", clamavDBDir)
	line("LogFile", "/var/log/clamav/clamav.log")
	line("LogTime", "true")
	line("LogRotate", "true")
	line("LogClean", "false")
	line("LogSyslog", "false")
	line("ExtendedDetectionInfo", "true")
	line("FollowDirectorySymlinks", "false")
	line("FollowFileSymlinks", "false")
	line("CrossFilesystems", "true")
	line("SelfCheck", 3600)
	line("Foreground", "false")
	line("MaxThreads", 4)
	line("MaxConnectionQueueLength", 15)
	line("ReadTimeout", 180)
	line("CommandReadTimeout", 30)
	line("ScanArchive", "true")
	line("ScanPE", "true")
	line("ScanELF", "true")
	line("ScanOLE2", "true")
	line("ScanPDF", "true")
	line("ScanHTML", "true")
	line("ScanMail", "false")
	line("HeuristicAlerts", "true")
	line("MaxDirectoryRecursion", 20)
	line("MaxRecursion", 16)
	line("MaxFiles", 10000)
	line("MaxFileSize", fmt.Sprintf("%dM", in.MaxFileMB))
	line("MaxScanSize", fmt.Sprintf("%dM", min(4*in.MaxFileMB, 4095)))
	line("StreamMaxLength", fmt.Sprintf("%dM", in.MaxFileMB))
	return []byte(b.String())
}

// renderFreshclam renders freshclam.conf: how often the signatures are
// checked for, and telling the scanner when new ones arrive.
func renderFreshclam(in ClamConfigInput) []byte {
	var b strings.Builder
	b.WriteString(header)
	line := func(k string, v any) { fmt.Fprintf(&b, "%s %v\n", k, v) }
	line("DatabaseOwner", "clamav")
	line("DatabaseDirectory", clamavDBDir)
	line("UpdateLogFile", "/var/log/clamav/freshclam.log")
	line("LogTime", "true")
	line("LogSyslog", "false")
	line("Foreground", "false")
	line("MaxAttempts", 5)
	line("DatabaseMirror", "database.clamav.net")
	line("DNSDatabaseInfo", "current.cvd.clamav.net")
	line("ScriptedUpdates", "yes")
	line("TestDatabases", "yes")
	line("Bytecode", "true")
	line("ConnectTimeout", 30)
	line("ReceiveTimeout", 0)
	line("NotifyClamd", clamdConf)
	line("Checks", in.SignatureChecks)
	return []byte(b.String())
}
