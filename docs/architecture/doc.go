// Package architecture holds the tests that keep these documents true to
// the code:
//
//   - internals.md's examples are kept here as they are shown, and run
//     against a simulated server;
//   - the commit rules in conventions.md are those the Sign-off workflow
//     enforces and the contributing guides repeat, and the commits that
//     aren't pushed yet keep them: their subjects are short, and merges
//     keep none of the conflict notes git adds. make check runs these
//     tests afresh, since go test doesn't see the commits change;
//   - decision R4 names every license the license check lets through, and
//     decision D1 every directory of Racksail's the installer makes, the
//     system disk mounts and the core names;
//   - the modules modules.md and the site's pages put in no profile, or say
//     turn themselves on, are those whose manifests say so;
//   - overview.md and the setup wizard's page take the wizard's steps in its
//     order, and overview.md names every subvolume of the system disk;
//   - .gitattributes and the Makefile mark the files internals.md's table
//     of generated files lists, and the clients the feature list and the
//     site's pages call generated are those the repository generates;
//   - the repository layout in conventions.md and the table of packages in
//     internals.md list every directory and package there is, and the
//     layout says a package serves only what its code serves;
//   - the binary compiles its patterns when they're first used, as
//     internals.md says;
//   - the paths of the API, the operations, the agent's operations, and the
//     error codes, kinds, prefixes and events these documents and the
//     site's pages give as examples are ones the code has;
//   - what these documents, the site's pages and the code's comments say
//     of the agent protocol's versions is agent.ProtocolVersion's rule;
//   - these documents, the site's pages and the comments of the code above
//     the system layer speak of systemctl set-property only while Racksail
//     uses it.
package architecture
