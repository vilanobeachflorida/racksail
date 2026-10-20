// Package builder builds runtimes from recipes: a runtime, its exact
// version, PHP extensions with their PECL releases, build options and
// php.ini defaults, whose hash is the build's identity. Its tables say
// what every PHP version from 5.4 to 8.5, and Node.js, Python and Ruby,
// can be built with, and which Debian release's build root builds each,
// made with mmdebstrap from snapshot.debian.org as it was on a fixed day.
//
// A recipe's build comes from the cache, from Racksail's registry as a
// signed prebuilt bundle (see package oci), or from a build job that
// compiles it on the server at idle priority in a sandboxed transient
// unit, copying its journal into the job's log. Bundles carry their own
// libraries, find their own files wherever they are, state inside what
// they are, and are installed in /opt/racksail/runtimes/builds/<hash>,
// where the web module runs a site's runtime from when the site names a
// build; each recipe has a link that moves to a new build in one rename,
// restarting what runs on it and moving back when its checks fail. Builds
// nothing uses are cleaned up after the days the cache keeps them.
//
// Other modules get builds through the builder.runtimes capability. Its
// screens live in ui/src/modules/builder and its documentation in
// docs/site/src/content/docs/modules/builder.md.
package builder
