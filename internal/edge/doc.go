// Package edge is Racksail's front door: an embedded Caddy that handles
// TLS, routing, static files, proxying and FastCGI for every site and app.
//
// The panel owns the routing table and sends it to the edge process over
// the edge's admin socket; routes are grouped by the resource that owns
// them and replaced per owner. Caddy's configuration holds no routes:
// Racksail's router module serves them from the Table and compiles each
// one into Caddy handlers in a context of its own, so adding, changing or
// removing a site never reloads Caddy. Upstreams of sleeping sites are
// socket-activated by systemd, and WakeProxy forwards to them once they
// have started.
//
// Certificates come through ACME: HTTP-01 and TLS-ALPN-01 for names,
// DNS-01 for wildcards with records the panel's DNS module publishes, and
// short-lived certificates for IP addresses. Routes in the on-demand mode
// get certificates at their first handshake, after the panel approves the
// name when the route asks it to. Uploaded certificates are served as they
// are, and names no public CA certifies, as well as everything in
// development, get certificates from a local CA. The edge obtains the
// certificates of auto routes before anyone visits, renews them whether or
// not anyone does, and reports their expiry. A bundle route has one
// certificate for all its hosts, which the edge obtains and renews itself
// and gives the panel, key and all, for services that answer on the same
// names, such as mail.
//
// A route with Auth asks the panel about every request first (forward
// authentication): the panel's answer goes back to the client unless it is
// 2xx, which lets the request through with the headers about the person
// the panel sent, after removing any of them the client sent. The browser
// comes back from signing in to the panel below the route's own path, which
// the edge passes to the panel without asking.
//
// A route can have a port of the server in place of hosts, where there is
// no name to serve an app under, as on a server at home. The edge listens
// on those ports itself, with the certificate the panel serves itself with,
// and hands their connections to Caddy, so they open and close with their
// routes and never reload it either. Browsers share cookies among all the
// ports of a host, so what is behind such a port never gets the panel's
// cookies and sets none by their names.
//
// The edge only serves once the table holds a route that isn't passive,
// and stops when the last one goes. It listens on its own ports, 80 and 443
// on a server, only while one of them has hosts: Caddy reloads for the first
// such route beside those at ports, and when the last one goes. Something
// else on the server that listens there holds up the routes with hosts
// alone. It keeps its settings, certificates, the panel's certificate and
// the last routing table in its state directory, so a restarted edge serves
// its sites before the panel gets in touch.
package edge
