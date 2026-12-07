// Package hugepages keeps a process's memory out of transparent huge pages:
// a program that imports it, as the racksail command does, runs without
// them, and so do the commands it starts.
//
// Debian's kernel backs the anonymous memory a process touches with 2 MiB
// pages wherever it can. Go's runtime gives memory back to the system a few
// pages at a time, and a page given back from inside a huge page stays
// charged to the service, with the rest of its huge page, until the kernel
// runs short of memory and splits it. Racksail's services give back what
// they don't use whenever they are idle, as their idle memory targets have
// them do (decision R5 in docs/architecture/decisions.md), so their memory
// has to come in the pages the runtime gives back.
package hugepages
