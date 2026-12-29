---
title: "The edge"
description: "The web server in front of every site and app: routing, certificates and sleeping sites."
---

The edge answers every request to the server's sites and apps. It is Caddy, embedded in the Racksail binary with Racksail's own modules, running as the unprivileged `racksail-edge` user, whose one privilege is to listen on ports below 1024, for 80 and 443.

## Routes

The panel keeps a routing table and sends it to the edge. A route matches some host names (names, wildcards such as `*.example.com`, IP addresses, or any name no other route has) and optionally a path, and says what to do:

- serve static files, never following links out of the site's directory and never listing directories;
- proxy to a port or a Unix socket, across several upstreams with health checks;
- run PHP through FastCGI, with a front controller for paths that aren't files, and other front controllers for those below given paths, such as Magento's `get.php` below `/media/`;
- redirect, or answer with a fixed response.

A route can have a port of the server in place of names, for what is published [without a host name](../../modules/containers/#without-a-host-name) while the panel has no full one. It answers whatever reaches that port, by any name or address, and is served nowhere else. The edge opens the port itself, for HTTPS with the certificate the panel's own port has, and closes it with the route. When something else on the server already listens there, that route alone waits for it to stop. Browsers share cookies among all the ports of a name or an address, so the edge takes the panel's own, and those of its sign-in, out of what it passes on to anything but the panel.

Routing a site never reloads the edge: each route is set up on its own while everything else keeps serving, and removing a site drops its route the same way. The one time the edge reloads for a site is to drop from its cache a certificate it no longer needs: when an automatic certificate's name stops being served — the site removed, its host names changed, or its TLS mode moved off automatic — the edge reloads a couple of minutes later, gathering a few such changes first. It also reloads when the first name comes to an edge that only served ports, and when the last one goes while ports stay, to open and close 80 and 443. Requests under way are answered all the same. Responses are compressed with zstd or gzip, and HTTP/1.1, HTTP/2 and HTTP/3 are served.

What a route carries from the panel, such as custom headers or an application's environment, reaches the edge as plain text: nothing in it can read files or the environment through Caddy's placeholders. No route can serve the edge's own files, its state or the certificates it reads, even when a site's directory is made a link to them.

The edge doesn't even run until a module routes something through it: systemd holds its socket, and the panel only reaches it once there is a route to serve. From then on the edge starts at boot too, so sites come back after a restart without waiting for the panel. When the last route goes, the edge stops listening, no longer starts at boot and exits after a few idle minutes.

The edge listens on 80 and 443 only while it serves something at a name, since the firewall opens them for nothing else. So with nothing but apps at ports of their own, another program on the server may have the two, such as a proxy in a container. Something published at a name then waits until they're free, and what has a port goes on being served. The panel keeps its own port; while the edge serves something at a name, the panel is also reachable on 443 under its hostname and at the server's shared addresses, and its own port serves the certificates the edge keeps for them.

## Certificates

Each route says how it gets its certificate:

- **Automatic** (the default): the edge obtains it from Let's Encrypt before anyone visits and renews it whether or not anyone does. Names are validated over HTTP or TLS-ALPN; wildcards over DNS, with records Racksail's DNS module publishes; IP addresses get short-lived certificates.
- **On demand**: the certificate is obtained at the first visit. Routes that match names nobody listed, such as customers' own domains, have the panel approve each name first. A certificate belongs to a name, not a path, so a host that only has routes for paths below its root, such as `/api`, gets its certificate from them.
- **Uploaded**: a certificate an account uploaded, or brought from another panel, is served as it is for the names it is for. The [web hosting module](../../modules/web/#uploaded-certificates) checks it against its key and installs both in `/etc/racksail/certs`, readable by the edge alone.
- **Off**: the route is only served over plain HTTP.

**Settings → Certificates** has [the file that makes your devices trust the server](../../install/trust/), and lists every certificate the edge serves with its names, issuer, expiry and status, and what uses it, by name, such as a site or the panel, those that failed or expire within two weeks first. An uploaded one shows the name it was uploaded under. When the edge couldn't get or renew one, the list says so in plain words, with the error the edge got under **Details**. The list keeps up as the edge obtains, renews and drops certificates, without reloading the page. Those the edge obtains and renews itself can be renewed there ahead of their schedule; an uploaded one is renewed where it came from, and uploaded again. `racksail certificate list`, `racksail certificate watch` and `racksail certificate renew <name>` do the same from a shell, and all of them need a grant on the whole server: certificates belong to the server, whoever's names they are for. The panel can also hand a certificate to other services that serve the same names, such as mail. In development everything comes from a local CA of the edge's own.

No public CA certifies private addresses, or names under domains nobody registers names in, such as `cloud.home.arpa`, `nas.lan` and `wiki.test`. The [server's own authority](../../install/trust/) does, so a device that has its file opens them without a warning, as it does the panel. The edge never has the authority's key: it asks the panel to sign, and the panel signs only for what it has the edge serve. The local CA, which no device trusts, stands in while the panel is away, and for names the authority may not vouch for, such as `wiki` alone. It does so on a cluster's other servers too. A server set to use a CA other than Let's Encrypt asks that one for names such as `nas.lan`, since it may be a private one that knows them.

## Pages

The pages the edge answers with itself, such as a missing file, an address a site refuses, its firewall's refusal or a name no site has, are in the language the visitor's browser asks for. A site's pages, its maintenance and suspension pages included, wear the theme of whoever hosts it, with the theme's error, maintenance and suspension templates and its logo. So do the pages at a reseller's panel host name, at the mail setup names of its customers' domains, such as `autoconfig.example.com`, and for what its customers' apps publish, in the reseller's theme while the reseller has one, and they follow when it changes. Anything else, such as a name no site has, the panel's own address and what the panel publishes for the server's own customers, wears the server's theme, or Racksail's while the server has none, and follows when it changes, on the edges of a cluster's other servers within a minute. A logo too large for a page is left out of it, for the theme's mark if that fits. An error page for a site says what went wrong, such as a form sent to an address that only serves a file or an error of the site's own, and shows an ID that the site's log of visits keeps, so whoever saw it can say which visit it was, and searching the site's logs for it finds it.

## Sleeping sites

A site can sleep when nobody uses it. systemd holds its socket, so the first request starts it: the edge waits while the site starts, and the visitor gets the page. Once the site has been idle for a while, it stops again.

## State

The edge keeps its certificates, ACME accounts, settings, the last routing table and the panel's certificate, for what has a port, in `/var/lib/racksail-edge`. A restarted edge serves its sites again before the panel gets in touch.
