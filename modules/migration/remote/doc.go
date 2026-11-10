// Package remote reaches the servers migrations import from. Its agent
// operations read a source over SSH with its host key pinned, run the
// commands sources read themselves with, copy files and Maildir folders
// with rsync, keep what a command such as mysqldump prints, copy mailboxes
// from an IMAP server with mbsync, and change files on a source that lets
// the migration, such as its DNS zones at cutover. Session runs them for
// the sources the migration module comes with.
//
// Everything that reaches a source runs as racksail-migration, a system
// user of its own, from a private directory under /run/racksail that holds
// the key, password and known host key of one call and goes when the call
// ends. What it renders, the ssh and rsync command lines, the remote
// command and mbsync's configuration, is pure and kept in golden files.
package remote
