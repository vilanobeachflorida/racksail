---
title: "Containers"
description: "Container apps, compose stacks, images, networks, volumes and app updates."
---

The containers module runs software that ships as container images: media servers such as Jellyfin or Plex, Home Assistant, Nextcloud, Paperless and anything else on Docker Hub, GitHub's registry or your own. It runs single-image **apps** and **compose stacks** made from any `docker-compose.yml`, keeps their data where backups find it, publishes their web interfaces with HTTPS, and checks their images for updates, with a way back after each update and, while the Backups module is on, a snapshot of the data before it.

Find it under **Containers** in the panel. The screen lists the apps and stacks, what each is doing, whether an update is waiting and where its web interface is. Every change, installing an app as much as stopping one, is previewed before it applies and can be undone like any other.

## Engines

The server's own apps run in **Docker Engine**, or in **Podman** when you choose it in **Settings → Containers → Container engine**. The engine can only change while the server has no apps or stacks. Nothing is installed when the module is turned on: the engine's packages come with the server's first app, stack or container network.

An account's apps always run in the account's own **rootless Podman**, as the account's user, inside the account's slice, so they share the account's CPU and memory limits and never see other accounts' containers. It is set up the first time the account runs a container. An account's apps can't have the server's graphics, its devices, every privilege or the server's own network, and they mount directories of the account only, never file shares. Racksail reaches an account's Podman only through the socket in the account's runtime directory, never through a symbolic link, and only while the process listening there runs as the account's user and says it runs rootless, so nothing the account puts in its own directories leads Racksail to the server's engine in its place.

With the [Multi-server](../cluster/) module, an account's Podman runs on the server the account runs on, with its apps and stacks: their output, what they use, their shells, images, crashes and health checks are read there. The server's own apps stay on the panel's own server, and turning the module off stops the engines there alone, while removing it with its data also clears what the engines kept on the other servers apps ran on.

On a server that sells hosting with the **Hosting business** module, an account installs and starts apps and stacks only on a hosting plan that includes container images. Installing an app or a stack for an account whose plan leaves them out is refused, and so is starting one that is stopped, whether with **Start** or by changing its settings. What an account ran before it moved to such a plan keeps running, and its settings can still change, until someone stops it. No plan holds back an account without hosting, nor any account of a server without the Hosting business module.

## Installing an app

**Install an app** offers three ways in. In each, **Owner** says whose app it is: the server's, or one of the accounts you can manage.

### From an image

Name the image and its tag, such as `jellyfin/jellyfin:10.10` or `ghcr.io/home-assistant/home-assistant:stable`; the app's name is suggested from it. The name names the container and the app's data directory, so it can't change later. Then add what the app needs:

- **Ports** it publishes on the server. **Open in the firewall** lets other devices reach a port: everyone, or only the networks you name beside it, such as `192.168.1.0/24, 10.8.0.0/24`. A server app's open port listens on the **Address** you give, one of the server's such as `192.168.1.10`, or on every one of them when you leave it empty. A port that isn't open is published on the server's loopback address only, for the server itself, as [Ports and the firewall](#ports-and-the-firewall) explains. An account's apps and stacks publish ports from 57000 to 61999, a range the panel hands out to nothing else, so an account's app is never given a port that sites, the server's services, accounts' database servers or another account's apps are reached at. That is what the panel allocates: a program an account runs itself, from its shell or in its own Podman outside the panel, can still listen on a port of the range that is free at the time, as on any free port, and an app whose port it took then can't start until it lets go.
- **Volumes**. **App data** is a directory kept in the app's data directory and backed up with it, unless it is left out of backups, as for caches. A **server directory** mounts a path below `/srv/racksail` or on a data disk under `/mnt/racksail`, such as a media library, read-only if you like; the server's apps mount nothing in an account's directory. The directory has to be there already, since nothing makes it for the app: a change that mounts one that isn't is refused when you review it, naming the path. **Memory** is a tmpfs that is gone when the app stops. A **file share** mounts one of the server's shares from the Shares module while that module is on, wherever the share's data is: all of it, or one folder of it, such as `Movies` or `TV/New`. The folder is made if the share doesn't have it, as the share's other folders are. An account's apps mount no shares, since they run as the account's user, and a share's files are for the users of the share alone.
- **Environment variables**, one `NAME=value` per line, and **secret variables** for passwords and API keys, which are kept as secrets, never shown again and left out of change previews.
- Its **web interface**: the port it listens on inside the container, and whether to publish it, as below.
- **Updates**: when to look for a newer image, and **when to start it again** if it stops.
- **Let it use the server's Intel or AMD graphics**, for hardware video transcoding through `/dev/dri`.

**More settings** has the network, the CPU and memory the app may use, its **health check**, the **private registry** its image comes from, a **database** of its own on the server's database servers, devices such as `/dev/ttyUSB0` for a Zigbee stick, and the settings that need care. A private registry takes its host, such as `ghcr.io`, who signs in, and the password or token, which is kept as a secret, never shown again and only ever given to that registry; leave the password empty to keep the one saved. The health check is the image's own unless you give a shell line that succeeds while the app works, such as `curl -f http://localhost:8096/health`, or turn it off; an app whose check fails shows as unhealthy, and as degraded until the check passes again, which an installed item's health checks report too, and is an event. An app whose container keeps stopping, as one whose program can't start does, says **Keeps stopping**, and shows as degraded with the last lines the container wrote, once the engine started it again three times in fifteen minutes; that too is an event and what an installed item's health checks report, until fifteen minutes pass with fewer than three restarts, or a change of its settings makes the container again. Once a container that stopped, kept stopping or failed its check works again, that is an event as well, which takes the alerts about it out of **Needs your attention**: for a stack, only those about that container. Installing or changing an app waits for its container to run, and with a health check for the check to pass, and fails with the end of the container's output when the container stops, keeps stopping or fails its check. The API takes everything else an app can have: the command and entrypoint, the user it runs as, the check's timings, extra capabilities and labels.

### From an Unraid template

Paste a template from `/boot/config/plugins/dockerMan/templates-user` on an Unraid server, or choose its file, and **Read the template**. Its appdata paths become the app's data volumes, its masked variables secret variables, its ports and paths the app's, and its extra parameters the settings they stand for. What the template asks for that the app does differently, such as a share path that needs a directory of this server, is listed above the settings, which you check and change before reviewing the change. So is what stays with Unraid: the tailnet its Tailscale integration joins the app to, and the networks besides the app's own that the template's `ExtraNetworks` names, since an app here joins one network. To keep the app on your tailnet, run it in a stack beside a Tailscale container, on whose network it runs with `network_mode: service:`.

### From a compose file

**From a compose file** makes a compose stack: paste the file, add the values for the `${NAME}` variables it refers to, and **Check the file**. The panel reads it as the stack would run it and lists its services, their images, ports and mounts, and what the stack does without, such as `build:`, which needs images that already exist. Named volumes and relative paths become directories in the stack's data directory, so backups cover them. A path of the server a service binds, such as `/srv/racksail/media:/media`, has to be there already, as an app's server directory does. Choose which services' web interfaces to publish and which published ports to open in the firewall, to everyone or only the networks you name. A port the file publishes on one address, such as `127.0.0.1:9000:9000`, stays there, and one on the loopback address is the server's alone, so there's nothing to open.

The stack's data directory is the compose file's directory, so what a file keeps next to it lives there:

- `env_file:` reads files of variables from the data directory, in order, below the service's own `environment`. `.env` stands for the stack's variables, as a `.env` file next to a compose file holds them, secret ones included. A file marked `required: false` may be missing. A change to an env file applies the next time the stack is applied, such as when you save it.
- `secrets:` and `configs:` are mounted read-only into the services that name them, secrets in `/run/secrets`. Those kept in files, such as `db_password: {file: ./secrets/db.txt}`, are read from the data directory, so put the files there before the stack starts. Those that come from a variable, such as `db_password: {environment: DB_PASSWORD}`, take its value from the stack's variables or secret variables, and configs can give their `content:` in the file; the stack writes these to `.compose` in its data directory each time it applies, and leaves them out of its backups and of the archive an account moves with, since the panel keeps their values and writes them again. Secrets and configs that only a swarm has, marked `external`, aren't read.
- `extends:` takes the settings of another service of the same file, with the service's own on top. To extend a service of another file, copy that service into this one first.
- `network_mode: service:vpn` runs a service on the network of another of the stack's services, as a VPN container's clients do. That service publishes the ports and the web interfaces of both.

A stack's **Compose file** tab edits the file later: change it, check it and review what the change does to the running services.

## Settings that need care

Three settings give a container more than a container should have, and each shows a warning to accept before the change goes ahead:

- **Run with every privilege of the server** gives the app every device and privilege, as if it ran outside a container.
- **Let it control the container engine through its socket** mounts the engine's socket, through which the app could start containers with any privilege and read any file of the server.
- **The server's own network** makes every port the app listens on the server's own.

Accepting a warning records it with the app, in `acceptRisks`, so the panel, the API and the assistant all refuse these settings until someone accepts them. A compose file that asks for them, with `privileged: true`, `network_mode: host` or a mounted engine socket, needs the same.

Running privileged, the engine's socket, capabilities that give as much, such as `SYS_ADMIN`, the server's input devices, `/dev/uinput`, `/dev/input/*` and `/dev/hidraw*`, its USB bus, `/dev/bus/usb`, and its own serial ports, such as `/dev/ttyS0` and `/dev/ttyAMA0`, could take the server over: with them an app could read what admins type at the server's console, a serial one included, their passwords among it, type there itself, or take a USB keyboard or disk from the server and use it directly. So on the server's own engine they also need root's leave on the server, which a panel that was broken into can't give itself. USB serial adapters, such as a Zigbee stick at `/dev/ttyUSB0`, `/dev/ttyACM0` or its link under `/dev/serial/by-id`, don't need it. Until root makes the file `/var/lib/racksail-agent/allow-privileged-containers`, for example with `sudo touch /var/lib/racksail-agent/allow-privileged-containers`, the agent refuses to make such a container or run a command in one, and the panel says so before the change goes ahead. Deleting the file takes the leave back for what is made or shelled into from then on. The server's own network doesn't need it: an app on it gets the server's addresses and ports and the services that listen only on the server itself, as its warning says, but none of the server's files, devices or processes.

## Where data lives

The server's apps and stacks keep their data in `/srv/racksail/apps/<name>`, on the system disk, until you choose a storage pool in the engine's settings: app data then gets a volume of its own on that pool, with a quota if you set one. The location can't move while apps keep data in it, and the volume stays on the pool it was made on: to use another pool, clear the storage pool once no app or stack keeps its data there, which deletes the volume, then choose the new one. An account's apps keep theirs in the account's directory, under `/srv/racksail/accounts/<account>/apps/<name>`.

What apps keep is theirs alone. The server's app data location is for root only, which the engines, running as root, mount from all the same, and each app's or stack's data directory is for its owner only: root for the server's, the account's user for an account's. Other users of the server, such as accounts' SSH users and the processes of sites, can't read what an app writes, nor the secrets a stack is given as files. The directories volumes mount are made the first time an app needs them and then left to its containers, which give them the owners and modes they run with, as a database does its data directory.

Deleting an app or a stack deletes its data directory with everything in it, so each has one of its own: for the server's, a directory in the app data location, `/srv/racksail/apps` or the engine's volume on a pool; for an account's, one in its `apps` directory or right in its directory, other than `apps`, `sites` and hidden ones. A data directory that is, holds or is inside another app's or stack's, a pool, a share's or Racksail's own places is refused when the app or stack is created.

An engine mounts a volume's path as it finds it each time the container starts, so a path that is a symbolic link, or passes through one, is refused when the container is made. So, for the server's apps, is a path in a directory an account or its containers may change, where a link could later take its place: the server's engine runs as root and would mount whatever the link names.

The server's engines aren't given those paths at all. Racksail opens each directory or file a server app's container mounts itself, one name at a time without following a link, and mounts what it opened in `/run/racksail-pins`, where only root goes; the container mounts it from there. Before each start Racksail makes, and as it starts after a boot, ahead of the engines and the containers their restart policies start, Racksail checks the path again and pins what it names now. A link put in the place of a directory is never mounted: the container doesn't start until a directory is back. An account's engine runs as the account's user, who could reach what a link names anyway, so its containers mount their paths as they are.

Backups cover the app data volumes and a stack's directories, and the settings of every app and stack. While a backup snapshots an app's data, its container is paused for a moment so the files are consistent. It goes on whatever becomes of the backup. Moving an account to another server carries its apps and their data with it.

An app that keeps its data in MariaDB, MySQL or PostgreSQL can have its database on the server's database servers rather than in a container of its own, with the **Databases** module on. Under **More settings → Database**, choose what the app speaks and name the database, or set the app's `database` through the API, such as `{"name": "paperless", "family": "postgresql"}`. The Databases module makes it with a user and a password it keeps, in the same change, installing the engine the first time. The app reaches it through `DB_HOST`, `DB_PORT`, `DB_DATABASE`, `DB_USERNAME`, `DB_PASSWORD` and `DATABASE_URL`, or the variables its image reads, one `NAME=what` per line, such as `PAPERLESS_DBHOST=host` and `PAPERLESS_DBPASS=password`; the app's own variables go over them. Apps reach their database server over the network, never through its socket, which would let a container running as root in as the database's administrator. Removing the app removes its database with it; catalog apps that need one ask for it this way.

## Networks

Apps join the default network the server's apps share unless you choose otherwise. **Container networks**, under **Containers → Container networks**, add others:

- A **bridge** of its own behind the server, to keep a group of apps apart from the rest.
- **macvlan** or **ipvlan** networks, which give apps addresses of their own on the LAN, for apps other devices must find there, such as Home Assistant or Pi-hole. They sit on the server's LAN bridge when it has one, or on its main interface. Give the network the part of the LAN's range its containers take addresses from, kept apart from what the router's DHCP server hands out, and apps can have fixed addresses in it.

Networks can have IPv6 ranges too, and the default network gets IPv6 when the engine's settings turn it on. An account's networks are bridges in its own Podman.

### Ports and the firewall

The server's engine forwards what reaches a published port into the container itself, so a published port is reachable wherever its address is, and the firewall is what decides who reaches it:

- A port that is **open in the firewall** is published on the address you choose, every one of the server's when you choose none, and the firewall lets everyone in, or only the networks you name. It holds what the engine forwards to those networks too, so a media server's port opened to `192.168.1.0/24` answers the devices of your LAN and nobody on the internet. The server's deny list and bans still keep out whoever they name, and its allow list lets in whoever it names.
- A port that isn't open is published on the server's loopback address, `127.0.0.1`, so only the server itself reaches it, such as a site's code, a backup job or an SSH tunnel. Docker Engine as Debian ships it would pass on what another machine sends to that address as well, so the firewall drops it, even from addresses on the allow list.

Port 53 is also where the server's own resolver, systemd-resolved, listens, on loopback addresses. While an app or a stack answers DNS on every address, as Pi-hole and AdGuard Home do, the resolver leaves the port to it, and takes it back when none does. The server itself goes on resolving names either way. Where `/etc/resolv.conf` was written by hand and names that listener, the change is refused and says so.

Containers on a bridge reach other networks through the server, which hides them behind its own address, and the firewall lets their traffic out and the answers back in. An account's apps run in its rootless Podman, which publishes their ports as the account's user, and the firewall opens them, to everyone or only the networks you name, on the addresses the account is reached at: its own dedicated addresses, or the server's shared ones.

An app with an address of its own on the LAN, on a macvlan or ipvlan network, is reached at that address without passing the server's firewall, so its own settings decide who may use it.

## Web interfaces

A published web interface is served by the server's edge with HTTPS and a certificate of its own, at the host name you give, such as `media.example.com`. While you have none, it gets a temporary name under the server's or, when there is nothing to put one under, [a port of the server](#without-a-host-name). **Who can reach it** chooses between everyone, for interfaces with a sign-in of their own, and only people signed in to the panel who may use the app: the edge asks the panel about every request that comes through it first, and passes on who the person is. The edge reaches the interface on a port of the server's loopback address, from 56000 to 56999, so the app's own port needn't be published at all, and other machines can't reach that port, since the firewall drops what they send to the loopback address. Programs running on the server itself can reach that port without going through the edge, and one an account runs can listen on it while it is free, such as while the app is stopped or being updated, and so take the requests the edge sends there: on a server shared with other accounts, keep the interface's own sign-in on as well.

The edge is the panel's own, so web interfaces are published whichever modules are on. Should an interface the app asks to publish not be served, as after the panel's state was restored from a backup, which keeps no publications, the app's screen says so and Racksail publishes it again within a few minutes.

Apps with an address of their own on the LAN are reached at that address, and their interfaces aren't published through the edge.

### Without a host name

A temporary name goes under the panel's own, the [`hostname`](../../install/settings/#panel) in `racksail.toml`, such as `web-4k2m9x7q.panel.example.com`. At home the panel often has none, or one like `nas`, which no other name goes under. What you publish there without a host name gets a port of the server instead, one from 62000 to 62999 that nothing else uses:

- It opens at whatever name or address you reach the server by, such as `https://nas:62000` or `https://192.168.1.10:62000`. The app's page links to it at the one you opened the panel with.
- It keeps that port until you give it a host name or remove the app, even if the panel gets a full host name in the meantime. The firewall opens the port along with it, and closes it when it goes.
- It has the certificate the panel's own port has, so a device that [trusts the server](../../install/trust/) opens it without a warning too. If you told your browser to accept that certificate instead, it may ask again at the app's port.
- The panel's sign-in works there as it does at a host name. Signing in to one app doesn't open another, though whoever is signed in to the panel gets through to each app they may use without typing anything.

Browsers share cookies among all the ports of an address, so apps at the server's ports can read and set each other's. The edge keeps the panel's cookies from the apps it publishes there. An app that opens a port itself and speaks HTTPS at it doesn't pass the edge, and a browser sends it every cookie it has for the address, the panel's included. Among your own apps at home that does no harm, but give an app a host name of its own when it belongs to someone else, such as a customer, and open the ports of theirs in a browser that isn't signed in to the panel.

## Updates

Images are checked against their registries every 12 hours by default: the panel asks for the digest the image's tag points to now, and compares it with the one the app runs. Each app and stack has its own policy:

| Policy | What happens |
|---|---|
| Only when I ask | Nothing, until someone checks on the app's **Updates** tab. |
| On a schedule, and tell me | Checked on the schedule; a newer image shows in the attention inbox, where **Update now** applies it. This is the default. |
| On a schedule, and update in the update window | Also updated by itself in the engine's update window, 03:00 to 05:00 UTC unless you change it. |

Apps and stacks installed from the catalog are checked only when you ask: their new versions come from the catalog, as upgrades in the marketplace, with the images each release pins, while **Update** would move them off those pins to whatever their tag points to now.

**Update** pulls the newest image of the tag, takes a snapshot of the app's data first when the Backups module is on, and starts the app on the new image. The images it ran before are kept, two by default, and **Roll back** pins the app to the one before, or to a digest you name, optionally putting its data back as the snapshot before the update had it; the app then starts once its data is back, since the version before may not run on what the newer one made of it. A pinned app stays on that image until it is updated again. Images nothing uses or keeps are removed after updates unless the engine's settings keep them, and **Remove unused images** clears them at once.

## An app's screen

Choose an app in the list to open its screen. Its header says what it is doing and leads with the one thing to do next: **Start** for an app that is stopped, **Update** when a newer image is waiting, or **Open the web interface**. **Actions** has the rest: stop, restart, update, roll back and delete, each previewed before it happens.

- **Overview**: the container's state and health, when it started and how often the engine started it again, the image and digest it runs, whether an update is waiting, its limits, graphics and devices, the settings that need care it was given, where its web interface is, its ports with what the firewall lets through, its volumes with where each is on the server and whether backups cover it, and its network with its addresses.
- **Logs**: the output of its containers as they write it, the last 200 lines first. Pause it to read, filter it, or follow one service of a stack.
- **Console**: a shell in the running container, `sh`, `bash` or `ash`, as the container's user or one you name. It needs the `containers.app.exec` permission and that you have confirmed it's you recently, and each shell opened is recorded in the audit log. It closes once the sign-in it was opened with stops working, as when you sign out, your session ends or what you may do changes.
- **Usage**: the CPU, memory, network, disk and processes of each running container, measured again every few seconds.
- **Updates**: what the last check found, a check on demand, update and roll back, and whether an update takes a snapshot of the data first.
- **Settings**: the same settings as when it was installed, to change. Its name can't change. Secret variables are never shown: leave them empty to keep them, type them all again to replace them, or remove them. Changing the settings starts the container again with them, and its data stays. If someone else changes the app while you edit, the screen says so and starts you again from their settings rather than undo their change.
- **History** and **Events**: every version of its settings, with undo, and what happened to it.

A compose stack's screen has the same, with its services and the ports the firewall opens in the overview, a **Compose file** tab to edit the file, and **Settings** for its variables, secret variables, its private registry, the web interfaces of its services, the ports the firewall opens and who they let in, and its update policy. A stack whose file names a secret variable has to be given its value: a change that names one without setting it is refused, rather than running the stack with it empty.

An account's screen has an **Apps** tab with the apps and compose stacks the account runs in its own rootless Podman, and links to install more for it.

Crashes and failing health checks are events, so notification rules and automations can act on them, and the Monitoring module watches each app's containers and checks its web interface, at its health path when it has one.

## The engine's settings

**Settings → Containers → Container engine** shows the engines, the server's and each account's rootless Podman, with their versions and what they hold, and the images the server's engine keeps with the apps that use them. Its settings choose:

- Docker Engine or Podman for the server's apps.
- How much of each container's output is kept: three files of up to 10 MB by default.
- The default network's IPv4 range, and IPv6 with its range.
- Registry mirrors that Docker Hub images are pulled through.
- The storage pool app data goes in, and its quota.
- How often images are checked, or only when someone asks, and the update window.

Racksail writes Docker Engine's `daemon.json` and Podman's `containers.conf` from these settings, and hooks at `system.docker.daemon` and `system.podman.containers` may add to them, such as a log driver or DNS servers. Whoever asks, the engine never answers anywhere but its own socket, which only root reaches, runs no programs but its own, such as another runtime or hooks, keeps its state in its own directories, and gives no container more than the engine's defaults: settings that would, such as `hosts`, `runtimes` or `authorization-plugins` in `daemon.json`, are refused before anything is written.

A program in one of Docker Engine's containers may have 65,536 files open, and up to 524,288 when it asks for more. Debian's own setting is no limit at all, which makes some programs take minutes to start.

## Apps from the catalog

Apps in the catalog that ship as container images install as container apps, with their settings, their database and their web interface in one change, previewed like any other. What the install asks for, such as a domain or an admin password, goes where the app reads it.

For recipe authors: a recipe makes a `containers.app` resource, and a password or secret input goes into the app's secret variables, `secretEnv`, whose names `secretEnvNames` lists. The recipe engine takes `secretEnv` out of the app's settings and keeps it as a secret, so the value is never shown again:

```yaml
inputs:
  - {name: domain, type: domain, label: Domain, required: true}
  - {name: adminToken, type: password, label: Admin token, required: true, pattern: "[!#-~][ -~]{18,254}[!-~]"}
resources:
  - name: app
    kind: containers.app
    spec:
      name: vaultwarden
      image: vaultwarden/server:1.32.0
      env: {DOMAIN: "https://${inputs.domain}"}
      secretEnv: "ADMIN_TOKEN=${inputs.adminToken}"
      secretEnvNames: [ADMIN_TOKEN]
      volumes: [{name: data, path: /data}]
      web: {port: 80, publish: true, host: "${inputs.domain}", access: public}
      updates: {policy: manual}
```

A password input anywhere else, such as in `env`, is refused, since it would be kept in plain text.

An app that works at whatever address it's opened at can leave `required` out of its domain. Installed without one, its web interface gets a temporary name or [a port of the server](#without-a-host-name), and the install form says when it's a port. An app that has to be told its own address, as Vaultwarden is here, needs the domain.

`secretEnv` is read as an env file is, a variable to a line: the spaces a line ends with go, a value in double quotes loses them, and a line break starts another variable. Give each input written into it a `pattern` that refuses those, so a value is refused rather than reach the app changed: `[!#-~]([ -~]{0,254}[!-~])?` takes letters, digits, spaces and symbols, with no space at either end and no double quote first.

## From the API

```sh
api=https://panel.example.com:8443/api/v1
auth="Authorization: Bearer $RACKSAIL_TOKEN"
curl -H "$auth" "$api/containers/apps"                                        # the apps you can see
curl -H "$auth" -X POST "$api/containers/apps?dryRun=true" -d '{
  "scope": {"level": "server"},
  "spec": {"name": "jellyfin", "image": "jellyfin/jellyfin:10.10", "gpu": true,
           "volumes": [{"name": "config", "path": "/config"}, {"type": "host", "source": "/mnt/racksail/tank/media", "path": "/media", "readOnly": true}],
           "web": {"port": 8096, "publish": true, "host": "media.example.com", "access": "panel"}}
}'                                                                            # preview installing it
curl -H "$auth" "$api/containers/apps/{id}/logs?tail=100"                     # its last lines of output
curl -H "$auth" "$api/containers/apps/{id}/updates?check=true"                # ask the registry now
curl -H "$auth" -X POST "$api/containers/apps/{id}/actions/apply_update?dryRun=true"
curl -H "$auth" -X POST "$api/containers/compose/parse" -d '{"scope": {"level": "server"}, "compose": "services:\n  web:\n    image: nginx:1.27\n"}'
curl -H "$auth" -X POST "$api/containers/templates/unraid" -d "{\"scope\": {\"level\": \"server\"}, \"template\": $(jq -Rs . < plex.xml)}"
```

Secret variables go in the change's `secrets`, as `{"secretEnv": "NAME=value\n..."}`, beside the app's settings, which name them in `secretEnvNames`. An app or a stack whose images are private signs in with `registry`, the registry's host and a username, and the password or token in the change's `secrets` as `registry.password`; only that registry is ever given it, so a stack's public images are pulled as they are. `GET .../logs/stream` follows an app's output and `GET .../stats/stream` what its containers use, both as Server-Sent Events, and `GET .../exec` opens a shell over a WebSocket, as the console does. Stacks have the same operations under `/containers/stacks`.

What a compose file or a template asks for that the app or stack does differently comes back as `warnings`, each with a `code`, such as `compose.build`, its `params` and its English `message`, so a client can say it in its own words.
