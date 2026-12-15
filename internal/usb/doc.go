// Package usb runs Racksail from a USB stick (decision R6, described in
// docs/architecture/usb.md): the server copies the system's image from the
// stick into memory when it starts, keeps its settings on the stick and its
// data on one of its pools.
//
// Nothing here runs on a server that was installed to a disk. The image's
// boot script reads the stick, checks the image and applies the settings;
// Start then brings the data pool up and puts its folders in place before
// any service starts, Keep writes settings that changed back to the stick,
// and Stick is how every file gets onto it: beside the old one, read back
// and compared before it takes its place, so a power cut or a stick pulled
// out too early leaves the old one.
package usb
