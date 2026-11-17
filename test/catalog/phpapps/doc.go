// Package phpapps holds the simulated end-to-end tests of the official
// catalog's PHP apps. Each recipe in catalog/apps is published in a signed
// test catalog, installed into an account on a simulated server with the
// web and databases modules and the recipe engine wired as the panel wires
// them, checked, upgraded to a newer release and uninstalled. Upstream
// archives are stand-ins built by the tests, served at the recipes' own
// addresses with the checksums rewritten to match, so nothing goes over
// the network.
package phpapps
