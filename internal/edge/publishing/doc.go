// Package publishing is what the panel does with the edge for modules,
// since the edge is the core's: it provides capabilities.Edge
// (edge.routes), which serves an app's or a VM's web interface at a host
// name, and capabilities.Certificates (edge.certificates), which keeps a
// certificate for a service that isn't a website, whichever modules are
// on. What is published without a host name gets a temporary name under
// the server's, or a port of the server while that has no full name
// (ports.go).
//
// Publish keeps an owner's publications as core.publication resources and
// Request its certificates as core.service_certificate resources, both in
// the owner's scope and labelled with it, and their reconcilers make them
// the edge's routes: a proxy to the publication's upstream, and a bundle
// route whose one certificate names every host of the service, which the
// reconciler installs where the service reads it and reinstalls whenever
// the edge renews it (Run). Whenever what is installed, or why the edge
// couldn't get it, changes, the certificate's owner is reconciled again at
// once (reconcile.Notifier), so its configuration and status follow. Only
// Publish and Request change them (ManagedHooks), so nobody points a
// publication at another upstream.
//
// A publication with the panel's sign-in in front has the edge ask the
// panel about every request (Handler): a cookie of the publication's host
// whose sign-in still holds lets the request through with who the person
// is, and anyone else is sent to the panel (SignIn, among the API's
// routes), which sends them back with a one-time code the panel trades for
// that cookie. At a port of the server the cookie has a name of the port's
// own, since browsers share cookies among a host's ports, and the way back
// is to the host the panel was reached at. Sign-ins are kept as the hashes
// of their cookies (Sessions) and end with the panel session they came
// from.
package publishing
