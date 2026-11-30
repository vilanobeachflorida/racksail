// Package cluster runs Racksail on several servers.
//
// A server joins with a one-time token: its agent trades the token for a
// certificate the panel's own CA issues and from then on connects out to
// the panel's hub over mutual TLS, so it needs no open management port.
// Servers have roles and labels. New accounts go where the placement
// settings say, among the servers with the web role (the changeset
// pipeline asks the module through Options.Place); what an account owns
// follows the account, databases follow their database server, and
// anything else needing a role is checked against the role.
//
// While a server has the dns role, every zone gets a secondary there
// through the DNS capability, answering at the server's public addresses.
// Joined servers let each other through Racksail's firewall, and what runs
// on a joined server has the ports it opens opened in that server's
// firewall, which the cluster keeps in sets of its own there. Calls to a
// server whose release is too far from the panel's are refused, except to
// upgrade it, one server at a time.
//
// A move copies an account's files to its new server as many times as
// asked, subvolumes of their own as Btrfs snapshots sent from the last
// copy and the rest as archives, with its DNS TTLs kept short, then cuts
// over: a last copy, its resources placed on the new server and its
// records pointed there. A standby pair copies a server's data subvolumes to another with
// Btrfs send and receive, with dumps of its databases, and fails over by
// DNS or by moving a failover address, and back. A standby panel streams
// the panel's database with Litestream, a service the agent runs beside
// the panel, to a server, with the panel's secrets and their key, which
// `racksail agent promote` turns into the panel through the agent's
// operations.
//
// Its screens live in ui/src/modules/cluster and its documentation in
// docs/site/src/content/docs/modules/cluster.md.
package cluster
