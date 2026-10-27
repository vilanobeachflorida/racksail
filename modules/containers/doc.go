// Package containers runs containers: apps of one image, from catalog
// recipes or imported Unraid templates, and stacks from any compose file,
// with ports, volumes kept in a data directory of their own or mounted from
// shares, environment, limits, health checks, networks including addresses
// on the LAN, GPU access through /dev/dri, web interfaces published through
// the edge with the panel's sign-in in front, update checks with rollback
// and, while the backups module is on, a snapshot first, logs, statistics
// and shells.
//
// The server's own apps run in Docker Engine or Podman; an account's run
// in its own rootless Podman, inside the account's slice. The engines are
// reached through their HTTP APIs by the agent's containers.* operations,
// which system.Containers carries out on a real server and the simulated
// one alike.
//
// Its screens live in ui/src/modules/containers and its documentation in
// docs/site/src/content/docs/modules/containers.md.
package containers
