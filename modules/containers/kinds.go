package containers

import (
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// AppSpec is a container app: one container from an image, with its ports,
// volumes, environment, limits and how it is kept up to date.
type AppSpec struct {
	Name        string `json:"name" minLength:"1" maxLength:"40" pattern:"^[a-z0-9][a-z0-9-]*$" doc:"The app's name, which names its container and its data directory. It can't be changed." example:"jellyfin"`
	Description string `json:"description,omitempty" maxLength:"500" doc:"What the app is for"`
	Image       string `json:"image" minLength:"1" maxLength:"512" doc:"The container image, such as jellyfin/jellyfin:10.10 or ghcr.io/home-assistant/home-assistant:stable" example:"jellyfin/jellyfin:latest"`
	// Digest pins the app to an image, as rolling back does.
	Digest     string   `json:"digest,omitempty" pattern:"^(sha256:[a-f0-9]{64})?$" doc:"The image digest the app is pinned to, as rolling back sets it; it follows the image's tag when empty"`
	Command    []string `json:"command,omitempty" maxItems:"64" doc:"Replaces the image's command"`
	Entrypoint []string `json:"entrypoint,omitempty" maxItems:"16" doc:"Replaces the image's entrypoint"`
	// Env holds plain variables; SecretEnv refers to the app's secret
	// variables, KEY=value lines kept as one of its secrets.
	Env            map[string]string `json:"env,omitempty" doc:"Environment variables"`
	SecretEnv      string            `json:"secretEnv,omitempty" doc:"A reference to the app's secret environment variables, set through the change's secrets as KEY=value lines and never shown"`
	SecretEnvNames []string          `json:"secretEnvNames,omitempty" maxItems:"128" doc:"The names of the secret environment variables, which the screens show without their values"`
	Ports          []AppPort         `json:"ports,omitempty" maxItems:"64" doc:"Ports the app publishes on the server"`
	Volumes        []AppVolume       `json:"volumes,omitempty" maxItems:"64" doc:"What the app keeps and mounts"`
	// DataDir is where the app's data volumes are, chosen when it is
	// created: in the account's directory for an account's app, and in the
	// app data location of the server's engine for the server's.
	DataDir     string          `json:"dataDir,omitempty" doc:"Where the app's data volumes live on the server: a directory of its own in the app data location, or in the account's apps directory for an account's app. It is chosen when the app is created and can't be changed, and deleting the app deletes it with everything in it."`
	Network     AppNetwork      `json:"network,omitzero" doc:"How the app reaches the network"`
	Resources   AppResources    `json:"resources,omitzero" doc:"What the app may use"`
	Restart     string          `json:"restart,omitempty" enum:"no,always,unless-stopped,on-failure" doc:"When the engine starts the app again: no, always, unless-stopped or on-failure; unless-stopped when left out"`
	HealthCheck *AppHealthCheck `json:"healthCheck,omitempty" doc:"How the engine checks the app works; the image's own check when left out"`
	Web         *AppWeb         `json:"web,omitempty" doc:"The app's web interface and how it is published"`
	GPU         bool            `json:"gpu,omitempty" doc:"Whether the app may use the server's Intel or AMD graphics through /dev/dri, as for video transcoding"`
	Devices     []string        `json:"devices,omitempty" maxItems:"16" doc:"Further devices of the server the app may use, such as /dev/ttyUSB0 for a Zigbee stick"`
	Privileged  bool            `json:"privileged,omitempty" doc:"Whether the app runs with every privilege of the server, which acceptRisks must accept"`
	// DockerSocket mounts the engine's own socket into the app.
	DockerSocket bool     `json:"dockerSocket,omitempty" doc:"Whether the app may control the server's container engine through its socket, which acceptRisks must accept"`
	CapAdd       []string `json:"capAdd,omitempty" maxItems:"16" doc:"Linux capabilities the app gets beyond the default ones, such as NET_ADMIN"`
	// AcceptRisks names the settings with a warning that the person who
	// made the change accepted: privileged, docker-socket and host-network.
	AcceptRisks     []string          `json:"acceptRisks,omitempty" maxItems:"3" doc:"The warnings accepted for this app's settings: privileged, docker-socket and host-network"`
	User            string            `json:"user,omitempty" maxLength:"64" doc:"Who the app's command runs as inside the container, such as 1000:1000"`
	WorkingDir      string            `json:"workingDir,omitempty" maxLength:"512" doc:"Where the app's command starts"`
	Hostname        string            `json:"hostname,omitempty" maxLength:"63" doc:"The container's host name"`
	ContainerLabels map[string]string `json:"containerLabels,omitempty" doc:"Labels on the container, for apps that read them"`
	Updates         AppUpdates        `json:"updates,omitzero" doc:"How the app is kept up to date"`
	Registry        *RegistryLogin    `json:"registry,omitempty" doc:"How to sign in to the registry of a private image"`
	// Database is made on the server's database servers through the
	// databases module, and the app reaches it through its variables.
	Database *AppDatabase `json:"database,omitempty" doc:"A database the app gets on the server's database servers, which the Databases module makes, and the variables it reaches it through"`
	// Stopped is the wanted state; starting and stopping the app set it.
	Stopped bool `json:"stopped,omitempty" doc:"Whether the app is stopped, as stopping it sets"`
	// Refresh counts the updates asked for: each one pulls the image again.
	Refresh int `json:"refresh,omitempty" minimum:"0" doc:"How many updates were asked for; updating the app raises it, which pulls its image again"`
	// Source says where the settings came from, such as an Unraid template.
	Source string `json:"source,omitempty" maxLength:"200" doc:"Where the app's settings came from, such as the Unraid template it was imported from"`
}

// AppPort is a port an app publishes.
type AppPort struct {
	Name      string `json:"name,omitempty" maxLength:"40" doc:"What the port is for, such as web or dlna" example:"web"`
	Container uint16 `json:"container" minimum:"1" maximum:"65535" doc:"The port inside the container" example:"8096"`
	Host      uint16 `json:"host" minimum:"1" maximum:"65535" doc:"The port on the server" example:"8096"`
	Protocol  string `json:"protocol,omitempty" enum:"tcp,udp" doc:"tcp or udp; tcp when left out"`
	// Address limits an open port to one of the server's addresses.
	Address string `json:"address,omitempty" doc:"The server's address the port listens on while it is open in the firewall; every address when left out" example:"192.168.1.10"`
	// Open lets others reach the port through the firewall: everyone, or
	// the networks in From. A port that isn't open is published on the
	// loopback address, for the server alone.
	Open bool     `json:"open,omitempty" doc:"Whether the firewall lets others reach the port; one that isn't open is published on the loopback address, for the server alone"`
	From []string `json:"from,omitempty" maxItems:"16" doc:"The networks the firewall lets in, such as 192.168.1.0/24; everyone when left out"`
}

// Volume types.
const (
	VolumeData  = "data"
	VolumeShare = "share"
	VolumeHost  = "host"
	VolumeTmpfs = "tmpfs"
)

// AppVolume is something an app keeps or mounts.
type AppVolume struct {
	// Type is data for a directory the app keeps in its data directory,
	// share for a file share, host for a directory of the server, and
	// tmpfs for memory that is gone when the app stops.
	Type string `json:"type,omitempty" enum:"data,share,host,tmpfs" doc:"data: kept with the app and backed up with it; share: a file share, for the server's apps; host: a directory of the server; tmpfs: memory; data when left out"`
	// Name names a data volume's directory.
	Name string `json:"name,omitempty" maxLength:"64" pattern:"^([a-z0-9][a-z0-9._-]*)?$" doc:"The data volume's name, which names its directory in the app's data directory" example:"config"`
	Path string `json:"path" minLength:"1" maxLength:"512" doc:"Where it is mounted in the container" example:"/config"`
	// Share is the file share a share volume mounts, by its ID, as the
	// field's resource hint names its kind.
	Share store.ID `json:"share,omitempty" doc:"The file share a share volume mounts, one of the server's shares.share resources; an account's apps mount none"`
	// Folder is the folder of the share a share volume mounts, when it
	// isn't all of it. It is made when it isn't there.
	Folder string `json:"folder,omitempty" maxLength:"512" doc:"The folder of the share a share volume mounts, as a path in it, made when it isn't there; the whole share when left out" example:"Movies"`
	// Source is a host volume's directory, or where a share is.
	Source   string `json:"source,omitempty" maxLength:"512" doc:"The server's directory a host volume mounts; filled in with the share's directory for a share volume" example:"/mnt/racksail/tank/media"`
	ReadOnly bool   `json:"readOnly,omitempty" doc:"Whether it is mounted read-only"`
	SizeMB   int    `json:"sizeMB,omitempty" minimum:"0" doc:"The size of a tmpfs volume, in MB"`
	Exclude  bool   `json:"excludeFromBackups,omitempty" doc:"Whether backups leave a data volume out, as for caches"`
}

// shareKind is the kind of the file shares a share volume names, the
// shares module's. Apps know a share by its ID alone: whose it is and
// whether it is still there, as every resource says, are checked; where
// its files are comes from storage.pools, and what the archive calls it
// from the archive export of the module that keeps it.
const shareKind = "shares.share"

// Network modes of apps.
const (
	NetworkBridge = "bridge"
	NetworkHost   = "host"
	NetworkCustom = "network"
	NetworkNone   = "none"
)

// AppNetwork is how an app reaches the network.
type AppNetwork struct {
	// Mode is bridge for the default network the server's or the
	// account's apps share, host for the server's own network, network for
	// a containers.network such as one with its own LAN addresses, and
	// none.
	Mode string `json:"mode,omitempty" enum:"bridge,host,network,none" doc:"bridge: the default network apps share; host: the server's own network, which acceptRisks must accept; network: a network of its own, such as one giving apps addresses on the LAN; none"`
	// Network is the containers.network of mode network.
	Network store.ID `json:"network,omitempty" doc:"The container network of the network mode"`
	IPv4    string   `json:"ipv4,omitempty" doc:"A fixed IPv4 address on that network, such as one on the LAN" example:"192.168.1.40"`
	IPv6    string   `json:"ipv6,omitempty" doc:"A fixed IPv6 address on that network"`
	// Aliases are further names other containers reach it by.
	Aliases    []string `json:"aliases,omitempty" maxItems:"16" doc:"Further names other containers reach the app by"`
	DNS        []string `json:"dns,omitempty" maxItems:"8" doc:"Name servers the app uses instead of the engine's"`
	ExtraHosts []string `json:"extraHosts,omitempty" maxItems:"32" doc:"Further entries of the app's hosts file, as name:address"`
}

// AppResources is what an app may use.
type AppResources struct {
	CPUs                float64 `json:"cpus,omitempty" minimum:"0" maximum:"1024" doc:"How many CPUs' worth of time the app may use, such as 1.5"`
	MemoryMB            int     `json:"memoryMB,omitempty" minimum:"0" doc:"Memory the app may use, in MB"`
	MemoryReservationMB int     `json:"memoryReservationMB,omitempty" minimum:"0" doc:"Memory the app is meant to stay under when memory is short, in MB"`
	Pids                int     `json:"pids,omitempty" minimum:"0" doc:"How many processes the app may run"`
	ShmSizeMB           int     `json:"shmSizeMB,omitempty" minimum:"0" doc:"The size of the app's /dev/shm, in MB"`
}

// AppHealthCheck is how the engine checks that an app works.
type AppHealthCheck struct {
	// Command runs as it is; Shell runs through the container's shell.
	Command            []string `json:"command,omitempty" maxItems:"32" doc:"The command that checks the app, which succeeds when it works"`
	Shell              string   `json:"shell,omitempty" maxLength:"1024" doc:"A shell line that checks the app, instead of a command" example:"curl -f http://localhost:8096/health"`
	IntervalSeconds    int      `json:"intervalSeconds,omitempty" minimum:"0" doc:"How often the check runs, in seconds; 30 when left out"`
	TimeoutSeconds     int      `json:"timeoutSeconds,omitempty" minimum:"0" doc:"How long one check may take, in seconds; 10 when left out"`
	Retries            int      `json:"retries,omitempty" minimum:"0" doc:"How many failures in a row make the app unhealthy; 3 when left out"`
	StartPeriodSeconds int      `json:"startPeriodSeconds,omitempty" minimum:"0" doc:"How long failures don't count after the app starts, in seconds"`
	// Disabled turns the image's own check off.
	Disabled bool `json:"disabled,omitempty" doc:"Whether the image's own health check is turned off"`
}

// Access modes of published web interfaces.
const (
	AccessPublic = "public"
	AccessPanel  = "panel"
)

// AppWeb is an app's web interface.
type AppWeb struct {
	Port   uint16 `json:"port" minimum:"1" maximum:"65535" doc:"The port of the web interface inside the container" example:"8096"`
	Path   string `json:"path,omitempty" maxLength:"512" doc:"The path its pages start at; / when left out"`
	Scheme string `json:"scheme,omitempty" enum:"http,https" doc:"Whether the interface speaks http or https inside; http when left out"`
	// Publish serves it through the edge, at Host or, without one, at what
	// the edge gives it: a temporary name, or a port of the server.
	Publish bool   `json:"publish,omitempty" doc:"Whether the edge serves the interface with HTTPS"`
	Host    string `json:"host,omitempty" maxLength:"253" doc:"The host name it is served at; when left out, a temporary name under the server's, or a port of the server while the panel has no full host name" example:"media.example.com"`
	Access  string `json:"access,omitempty" enum:"public,panel" doc:"public lets everyone reach it, for interfaces with a sign-in of their own; panel lets in only people signed in to the panel who may use the app"`
	// LocalPort is where the server reaches the interface, on loopback.
	LocalPort uint16 `json:"localPort,omitempty" maximum:"65535" doc:"The port on the server's loopback address the edge reaches the interface at; chosen when left out"`
	// HealthPath is checked to say whether the interface answers.
	HealthPath string `json:"healthPath,omitempty" maxLength:"512" doc:"A path that answers when the app works, which monitoring checks"`
}

// Update policies.
const (
	UpdateManual = "manual"
	UpdateNotify = "notify"
	UpdateAuto   = "auto"
)

// AppUpdates is how an app is kept up to date.
type AppUpdates struct {
	// Policy is manual (only when someone checks), notify (checks on a
	// schedule and says so) or auto (also updates in the update window).
	Policy string `json:"policy,omitempty" enum:"manual,notify,auto" doc:"manual: checked only when someone asks; notify: checked on a schedule, and you're told; auto: also updated in the engine's update window; notify when left out"`
	// KeepImages is how many images from before updates are kept to roll
	// back to.
	KeepImages int `json:"keepImages,omitempty" minimum:"0" maximum:"10" doc:"How many earlier images are kept to roll back to; 2 when left out"`
}

// AppDatabase is a database made for an app.
type AppDatabase struct {
	// Name tells the app's databases apart and names the database.
	Name string `json:"name" minLength:"1" maxLength:"32" pattern:"^[a-z][a-z0-9_]*$" doc:"Names the database, such as nextcloud; the server's name for it starts with its owner's" example:"nextcloud"`
	// Family alone takes the server's default engine of it; Engine and
	// Version choose one.
	Family  string `json:"family,omitempty" enum:"mysql,postgresql,keyvalue" doc:"What the app speaks: mysql for MariaDB and MySQL, postgresql, or keyvalue for Valkey; the engine's when left out"`
	Engine  string `json:"engine,omitempty" enum:"mariadb,mysql,percona,postgresql,valkey,memcached" doc:"The database engine, when the app needs a particular one"`
	Version string `json:"version,omitempty" maxLength:"16" doc:"The engine's version, when the app needs a particular one" example:"16"`
	// Env names the variables the connection goes in, by what they hold;
	// the usual DB_* variables and DATABASE_URL when it is empty.
	Env map[string]string `json:"env,omitempty" doc:"The app's variables for the connection, each naming what it holds: host, port, database, username, password or url; DB_HOST, DB_PORT, DB_DATABASE, DB_USERNAME, DB_PASSWORD and DATABASE_URL when left out" example:"{\"MYSQL_HOST\":\"host\",\"MYSQL_PASSWORD\":\"password\"}"`
	// ID is the database made for the app, which making the app fills in.
	ID store.ID `json:"id,omitempty" doc:"The database made for the app, filled in when it is made"`
}

// RegistryLogin signs in to a private registry.
type RegistryLogin struct {
	Server   string `json:"server" maxLength:"253" doc:"The registry's host, such as ghcr.io" example:"ghcr.io"`
	Username string `json:"username" maxLength:"256" doc:"Who signs in"`
	// Password refers to one of the resource's secrets.
	Password string `json:"password,omitempty" doc:"A reference to the password or token, set through the change's secrets and never shown"`
}

// AppStatus is what the reconciler last saw of an app.
type AppStatus struct {
	store.Status
	// Engine is docker, podman, or podman:<user> for an account's rootless
	// Podman.
	Engine    string          `json:"engine,omitempty" doc:"The engine the app runs in: docker, podman, or podman:<account> for an account's own"`
	Container *ContainerState `json:"container,omitempty" doc:"The app's container as the engine last reported it"`
	Image     ImageState      `json:"image,omitzero" doc:"The image the app runs and the ones it can roll back to"`
	Update    UpdateState     `json:"update,omitzero" doc:"What the last check for a newer image found"`
	Volumes   []VolumeState   `json:"volumes,omitempty" doc:"Where the app's volumes are on the server"`
	Web       *WebState       `json:"web,omitempty" doc:"Where the app's web interface is"`
}

// ContainerState is a container as the engine reported it.
type ContainerState struct {
	Name         string               `json:"name" doc:"The container's name"`
	ID           string               `json:"id,omitempty" doc:"The engine's ID of the container"`
	State        string               `json:"state" doc:"What it is doing: created, running, paused, restarting, exited or dead"`
	Health       string               `json:"health,omitempty" doc:"What its health check found: starting, healthy or unhealthy"`
	StartedAt    *time.Time           `json:"startedAt,omitempty" doc:"When it last started"`
	ExitCode     int                  `json:"exitCode,omitempty" doc:"How its last run ended"`
	RestartCount int                  `json:"restartCount,omitempty" doc:"How often the engine started it again"`
	Ports        []system.PortBinding `json:"ports,omitempty" doc:"The ports it publishes"`
	Addresses    map[string]string    `json:"addresses,omitempty" doc:"Its addresses, by network"`
}

// ImageState is the image an app runs.
type ImageState struct {
	// Reference is the image as the app names it, in full.
	Reference string `json:"reference,omitempty" doc:"The image, as the app names it" example:"docker.io/jellyfin/jellyfin:latest"`
	ID        string `json:"id,omitempty" doc:"The engine's ID of the image"`
	Digest    string `json:"digest,omitempty" doc:"The registry digest of the image"`
	// Digests are every digest the image is known by in its registry,
	// which a check of its tag compares with.
	Digests []string `json:"digests,omitempty" doc:"Every registry digest the image is known by, as Podman knows a multi-arch image by its list's and its platform's"`
	// Previous are the digests it ran before, newest first, which it can
	// roll back to.
	Previous  []string   `json:"previous,omitempty" doc:"The digests the app ran before, newest first, which it can roll back to"`
	UpdatedAt *time.Time `json:"updatedAt,omitempty" doc:"When the app last moved to another image"`
	// Refresh is the spec's refresh the image was last pulled for.
	Refresh int `json:"refresh,omitempty" doc:"The update the image was last pulled for"`
}

// UpdateState is what the last check for a newer image found.
type UpdateState struct {
	// Image is what the check was of, by its tag, so a check from before
	// the app moved to another tag isn't taken for one of the new tag.
	Image     string     `json:"image,omitempty" doc:"The image the last check was of, by its tag"`
	Latest    string     `json:"latest,omitempty" doc:"The digest the image's tag points to in its registry"`
	Available bool       `json:"available,omitempty" doc:"Whether that is newer than what the app runs"`
	CheckedAt *time.Time `json:"checkedAt,omitempty" doc:"When the registry was last asked"`
	Error     string     `json:"error,omitempty" doc:"Why the last check failed"`
}

// VolumeState is where a volume is on the server.
type VolumeState struct {
	Name string `json:"name" doc:"The volume's name, or its path in the container"`
	Path string `json:"path" doc:"Where it is on the server"`
	// Folder is the folder of a share Path ends in.
	Folder string `json:"folder,omitempty" doc:"The folder of its share that is mounted, when it isn't all of it"`
}

// WebState is where an app's web interface is.
type WebState struct {
	URL string `json:"url,omitempty" doc:"Where people reach the interface through the edge, at its host name"`
	// Port is what an interface without a host name is reached at while the
	// server has no full name to give it one under. The server can't tell
	// which name or address of its people use, so there is no URL.
	Port  int    `json:"port,omitempty" doc:"The port of the server the edge serves the interface at, when there is no host name for it: it opens over HTTPS at any name or address the server is reached at" example:"62000"`
	Path  string `json:"path,omitempty" doc:"Where the interface's pages start at that port; / when left out"`
	Local string `json:"local,omitempty" doc:"Where the server reaches it, on loopback"`
	// Note says why an interface asked to be published isn't, in English;
	// NoteCode and NoteParams translate it, as an error's code does.
	Note       string         `json:"note,omitempty" doc:"Why the interface isn't published through the edge, in English"`
	NoteCode   i18n.Code      `json:"noteCode,omitempty" doc:"The code the screens translate the note with"`
	NoteParams map[string]any `json:"noteParams,omitempty" doc:"The values the note's message is filled in with"`
}

// StackSpec is a compose stack: several containers described by a compose
// file, with their networks and volumes.
type StackSpec struct {
	Name        string `json:"name" minLength:"1" maxLength:"40" pattern:"^[a-z0-9][a-z0-9-]*$" doc:"The stack's name, which names its containers, its networks and its data directory. It can't be changed." example:"nextcloud"`
	Description string `json:"description,omitempty" maxLength:"500" doc:"What the stack is for"`
	// Compose is the compose file, which ${...} in it refer to Env and the
	// secret variables for.
	Compose        string            `json:"compose" minLength:"1" maxLength:"262144" doc:"The compose file, in the YAML of the compose specification" example:"services:\n  web:\n    image: nginx:1.27\n"`
	Env            map[string]string `json:"env,omitempty" doc:"Variables the compose file refers to as ${NAME}, as a .env file would set them"`
	SecretEnv      string            `json:"secretEnv,omitempty" doc:"A reference to the stack's secret variables, set through the change's secrets as KEY=value lines and never shown"`
	SecretEnvNames []string          `json:"secretEnvNames,omitempty" maxItems:"128" doc:"The names of the secret variables, which the screens show without their values"`
	DataDir        string            `json:"dataDir,omitempty" doc:"Where the stack's named volumes and relative paths are on the server: a directory of its own in the app data location, or in the account's apps directory for an account's stack. It is chosen when the stack is created and can't be changed, and deleting the stack deletes it with everything in it."`
	Web            []StackWeb        `json:"web,omitempty" maxItems:"16" doc:"The web interfaces of the stack's services and how they are published"`
	Openings       []StackOpening    `json:"openings,omitempty" maxItems:"32" doc:"Published ports the firewall lets others reach; the others are published on the loopback address, for the server alone"`
	Updates        AppUpdates        `json:"updates,omitzero" doc:"How the stack is kept up to date"`
	AcceptRisks    []string          `json:"acceptRisks,omitempty" maxItems:"3" doc:"The warnings accepted for the compose file's settings: privileged, docker-socket and host-network"`
	// Digests pin services to images, as rolling back does.
	Digests map[string]string `json:"digests,omitempty" doc:"Image digests services are pinned to, by service, as rolling back sets them"`
	Stopped bool              `json:"stopped,omitempty" doc:"Whether the stack is stopped, as stopping it sets"`
	Refresh int               `json:"refresh,omitempty" minimum:"0" doc:"How many updates were asked for; updating the stack raises it, which pulls its images again"`
	Source  string            `json:"source,omitempty" maxLength:"200" doc:"Where the stack's compose file came from"`
	// Registry signs in to the registry of the stack's private images;
	// images of other registries are pulled without it.
	Registry *RegistryLogin `json:"registry,omitempty" doc:"How to sign in to the registry of the stack's private images; images of other registries are pulled without it"`
}

// StackWeb is the web interface of one of a stack's services.
type StackWeb struct {
	Service    string `json:"service" minLength:"1" doc:"The service whose interface it is"`
	Port       uint16 `json:"port" minimum:"1" maximum:"65535" doc:"The port of the interface inside the service's container"`
	Path       string `json:"path,omitempty" maxLength:"512" doc:"The path its pages start at"`
	Scheme     string `json:"scheme,omitempty" enum:"http,https" doc:"Whether it speaks http or https inside"`
	Publish    bool   `json:"publish,omitempty" doc:"Whether the edge serves it with HTTPS"`
	Host       string `json:"host,omitempty" maxLength:"253" doc:"The host name it is served at; when left out, a temporary name under the server's, or a port of the server while the panel has no full host name"`
	Access     string `json:"access,omitempty" enum:"public,panel" doc:"public or panel, as for an app"`
	LocalPort  uint16 `json:"localPort,omitempty" maximum:"65535" doc:"The port on the server's loopback address the edge reaches it at; chosen when left out"`
	HealthPath string `json:"healthPath,omitempty" maxLength:"512" doc:"A path that answers when the service works"`
}

// StackOpening lets others reach a port a stack publishes.
type StackOpening struct {
	Port     uint16   `json:"port" minimum:"1" maximum:"65535" doc:"The published port on the server"`
	Protocol string   `json:"protocol,omitempty" enum:"tcp,udp" doc:"tcp or udp; tcp when left out"`
	From     []string `json:"from,omitempty" maxItems:"16" doc:"The networks let in; everyone when left out"`
}

// StackStatus is what the reconciler last saw of a stack.
type StackStatus struct {
	store.Status
	Engine   string         `json:"engine,omitempty" doc:"The engine the stack runs in"`
	Services []ServiceState `json:"services,omitempty" doc:"The stack's services as the engine last reported them"`
	Networks []string       `json:"networks,omitempty" doc:"The networks the stack made"`
	Volumes  []VolumeState  `json:"volumes,omitempty" doc:"Where the stack's volumes are on the server"`
	Web      []WebState     `json:"web,omitempty" doc:"Where the stack's web interfaces are"`
	// Warnings are what the compose file has that Racksail leaves out.
	Warnings []Warning `json:"warnings,omitempty" doc:"What the compose file asks for that the stack does without"`
	// Refresh is the spec's refresh the images were last pulled for.
	Refresh int `json:"refresh,omitempty" doc:"The update the images were last pulled for"`
}

// ServiceState is one service of a stack.
type ServiceState struct {
	Name      string          `json:"name" doc:"The service's name"`
	Container *ContainerState `json:"container,omitempty" doc:"Its container"`
	Image     ImageState      `json:"image,omitzero" doc:"The image it runs"`
	Update    UpdateState     `json:"update,omitzero" doc:"What the last check for a newer image found"`
}

// NetworkSpec is a container network: a bridge of its own, or addresses
// on the LAN for apps that need to be found there, through macvlan or
// ipvlan.
type NetworkSpec struct {
	Name        string `json:"name" minLength:"1" maxLength:"40" pattern:"^[a-z0-9][a-z0-9-]*$" doc:"The network's name in the engine. It can't be changed." example:"lan"`
	Description string `json:"description,omitempty" maxLength:"500" doc:"What the network is for"`
	// Driver is bridge for a network of its own behind the server, and
	// macvlan or ipvlan for addresses on the LAN.
	Driver string `json:"driver,omitempty" enum:"bridge,macvlan,ipvlan" doc:"bridge: a network of its own behind the server; macvlan or ipvlan: addresses on the LAN, each container with its own; bridge when left out"`
	Subnet string `json:"subnet,omitempty" doc:"The network's IPv4 range; the engine picks one for a bridge when left out, and a LAN network takes the LAN's" example:"192.168.1.0/24"`
	// Gateway and IPRange: the LAN's router, and the part of the range the
	// engine hands out, which the LAN's DHCP server mustn't.
	Gateway  string `json:"gateway,omitempty" doc:"The network's gateway, such as the LAN's router" example:"192.168.1.1"`
	IPRange  string `json:"ipRange,omitempty" doc:"The part of the range containers get addresses from, kept apart from what the LAN's DHCP server hands out" example:"192.168.1.192/27"`
	IPv6     bool   `json:"ipv6,omitempty" doc:"Whether containers also get IPv6 addresses"`
	Subnet6  string `json:"subnet6,omitempty" doc:"The network's IPv6 range" example:"fd00:1::/64"`
	Gateway6 string `json:"gateway6,omitempty" doc:"Its IPv6 gateway"`
	// Parent is the interface a LAN network sits on.
	Parent string `json:"parent,omitempty" maxLength:"15" doc:"The interface a LAN network sits on; the server's LAN bridge, or its main interface, when left out"`
	// Mode is the macvlan or ipvlan mode.
	Mode     string `json:"mode,omitempty" enum:"bridge,l2,l3" doc:"bridge for macvlan; l2 or l3 for ipvlan; bridge or l2 when left out"`
	Internal bool   `json:"internal,omitempty" doc:"Whether the network reaches nothing beyond its containers"`
}

// NetworkStatus is what the reconciler last saw of a network.
type NetworkStatus struct {
	store.Status
	Engine     string                 `json:"engine,omitempty" doc:"The engine the network is in"`
	ID         string                 `json:"id,omitempty" doc:"The engine's ID of the network"`
	Parent     string                 `json:"parent,omitempty" doc:"The interface it sits on"`
	Subnets    []system.NetworkSubnet `json:"subnets,omitempty" doc:"Its address ranges"`
	Containers []string               `json:"containers,omitempty" doc:"The containers on it"`
}

// EngineSpec is how the server runs containers: the engine of its own apps,
// what the engines keep of logs, the default network, where app data goes
// and when apps are checked and updated. Accounts' apps always run in their
// own rootless Podman.
type EngineSpec struct {
	// Runtime is the engine of the server's own apps.
	Runtime string `json:"runtime,omitempty" enum:"docker,podman" doc:"The engine of the server's own apps: docker for Docker Engine or podman; docker when left out. It can't change while the server has apps, stacks or networks."`
	// LogMaxSizeMB and LogMaxFiles bound what the engine keeps of each
	// container's output.
	LogMaxSizeMB int `json:"logMaxSizeMB,omitempty" minimum:"0" maximum:"1024" doc:"How large a container's log file grows before the next one starts, in MB; 10 when left out"`
	LogMaxFiles  int `json:"logMaxFiles,omitempty" minimum:"0" maximum:"20" doc:"How many log files are kept per container; 3 when left out"`
	// IPv6 gives the default network IPv6 addresses from IPv6Subnet.
	IPv6       bool   `json:"ipv6,omitempty" doc:"Whether apps on the default network get IPv6 addresses"`
	IPv6Subnet string `json:"ipv6Subnet,omitempty" doc:"The default network's IPv6 range" example:"fd00:dead:beef::/64"`
	// DefaultSubnet is the default network's IPv4 range.
	DefaultSubnet   string   `json:"defaultSubnet,omitempty" doc:"The default network's IPv4 range; the engine picks one when left out" example:"172.30.0.0/16"`
	RegistryMirrors []string `json:"registryMirrors,omitempty" maxItems:"8" doc:"Mirrors Docker Hub images are pulled through" example:"https://mirror.gcr.io"`
	// DataPool is the storage pool the server's apps keep their data in.
	// The volume stays on the pool it was made on, so another pool is
	// chosen only after clearing it.
	DataPool store.ID `json:"dataPool,omitempty" doc:"The storage pool the server's apps keep their data in, as a volume of its own; the system disk when left out. The volume stays on that pool: to use another, clear it once no app or stack keeps its data there, then choose the new one."`
	// DataPath is where that is, filled in when the pool's volume is made.
	DataPath string `json:"dataPath,omitempty" doc:"Where the server's apps keep their data; filled in from the pool's volume"`
	// DataQuotaGB caps the app data volume.
	DataQuotaGB int `json:"dataQuotaGB,omitempty" minimum:"0" doc:"How large the app data volume may grow, in GB; no cap when left out"`
	// UpdateCheckHours is how often images are checked for updates.
	UpdateCheckHours int  `json:"updateCheckHours,omitempty" minimum:"0" maximum:"168" doc:"How often apps' images are checked for updates, in hours; 12 when left out, never with 0 and noUpdateChecks"`
	NoUpdateChecks   bool `json:"noUpdateChecks,omitempty" doc:"Whether images are only checked when someone asks"`
	// UpdateWindow is when apps with automatic updates are updated, in
	// UTC, as HH:MM-HH:MM.
	UpdateWindow string `json:"updateWindow,omitempty" pattern:"^([01][0-9]|2[0-3]):[0-5][0-9]-([01][0-9]|2[0-3]):[0-5][0-9]$" doc:"When apps with automatic updates are updated, in UTC, as HH:MM-HH:MM; 03:00-05:00 when left out" example:"03:00-05:00"`
	// KeepUnusedImages leaves images nothing uses on the server, which
	// updates otherwise remove beyond what apps keep to roll back to.
	KeepUnusedImages bool `json:"keepUnusedImages,omitempty" doc:"Whether images nothing uses stay after updates; they are removed when left out"`
}

// EngineStatus is what the reconciler last saw of the server's engine.
type EngineStatus struct {
	store.Status
	Runtime    string `json:"runtime,omitempty" doc:"The engine of the server's own apps"`
	Version    string `json:"version,omitempty" doc:"Its version"`
	Running    bool   `json:"running,omitempty" doc:"Whether it runs"`
	Containers int    `json:"containers,omitempty" doc:"How many containers it has"`
	Images     int    `json:"images,omitempty" doc:"How many images it keeps"`
	DataPath   string `json:"dataPath,omitempty" doc:"Where the server's apps keep their data"`
}

// Actions of apps and stacks.
type (
	// RollbackInput names the image to go back to.
	RollbackInput struct {
		Digest string `json:"digest,omitempty" pattern:"^(sha256:[a-f0-9]{64})?$" doc:"The digest to go back to; the one the app ran before when left out"`
		// Service is the stack's service to roll back; all of them when
		// left out.
		Service string `json:"service,omitempty" doc:"For a stack, the service to roll back; every service that moved when left out"`
		// RestoreData also puts the data back as the snapshot before the
		// last update has it.
		RestoreData bool `json:"restoreData,omitempty" doc:"Whether the app's data also goes back to the snapshot taken before its last update, which the Backups module takes while it is on"`
	}
	// UpdateOutput says what an update did.
	UpdateOutput struct {
		Images []string `json:"images" doc:"The images pulled"`
	}
)

// The kinds.
var (
	// AppKind is containers.app.
	AppKind = store.Define[AppSpec, AppStatus](store.KindInfo{
		Name: "containers.app", Prefix: "app", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeServer},
		Title: "App", Plural: "apps",
		Description: "A container app: one container from an image, with its ports, data volumes, environment, limits, health check and network. " +
			"The server's apps run in Docker Engine or Podman; an account's apps run in the account's own rootless Podman, inside its limits. " +
			"Web interfaces can be published through the edge with HTTPS and the panel's sign-in in front, and images are checked for updates, " +
			"with rollback after an update and, while the Backups module is on, a snapshot of the app's data before it.",
		Indexes: []store.Index{
			{Name: "name", Path: "name", Unique: true, PerScope: true, Conflict: ErrNameTaken},
			{Name: "image", Path: "image"},
		},
		Actions: []store.Action{
			{Name: "start", Title: "Start", Summary: "Start the app", Description: "Starts the app's container and keeps it running.", Risk: store.RiskLow, Reversible: true},
			{Name: "stop", Title: "Stop", Summary: "Stop the app", Description: "Stops the app's container and keeps it stopped, its data kept, until it is started again.", Risk: store.RiskMedium, Reversible: true},
			{Name: "restart", Title: "Restart", Summary: "Restart the app", Description: "Stops the app's container and starts it again.", Risk: store.RiskMedium},
			{Name: "apply_update", Title: "Update", ChangeTitle: "Update an app's image", Summary: "Update the app to its image's newest version",
				Description: "Pulls the newest image of the app's tag, the one the last check found when there was one, and starts the app on the new image, " +
					"after a snapshot of the app's data while the Backups module is on. The image it ran before is kept to roll back to.",
				Risk: store.RiskMedium, Long: true, Output: UpdateOutput{}},
			{Name: "roll_back", Title: "Roll back", ChangeTitle: "Roll back an app", Summary: "Go back to the image the app ran before an update",
				Description: "Pins the app to the image it ran before, or to the digest given, and optionally puts its data back as the snapshot taken before the last update had it, when there is one.",
				Risk:        store.RiskMedium, Reversible: true, Input: RollbackInput{}},
		},
		Risks: store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskHigh},
		UI: store.UIHints{
			Icon: "box", TitleField: "name", SubtitleField: "image",
			Columns: []store.Column{{Field: "spec.image"}, {Field: "status.container.state", Format: "badge"}, {Field: "status.phase", Format: "status"}, {Field: "createdAt", Format: "date"}},
			Groups: []store.FieldGroup{
				{Name: "image", Fields: []string{"name", "description", "image", "digest", "registry"}},
				{Name: "settings", Fields: []string{"ports", "volumes", "env", "secretEnv", "secretEnvNames", "web"}},
				{Name: "network", Fields: []string{"network"}, Advanced: true},
				{Name: "limits", Fields: []string{"resources", "restart", "healthCheck", "updates"}, Advanced: true},
				{Name: "advanced", Fields: []string{"database", "command", "entrypoint", "user", "workingDir", "hostname", "containerLabels", "gpu", "devices", "capAdd", "privileged", "dockerSocket", "acceptRisks", "dataDir", "stopped", "source"}, Advanced: true},
			},
			Fields: map[string]store.FieldHint{
				"name":              {CreateOnly: true},
				"dataDir":           {CreateOnly: true, Advanced: true},
				"secretEnv":         {Sensitive: true},
				"registry.password": {Sensitive: true},
				"stopped":           {Advanced: true},
				"description":       {Widget: "textarea"},
				"volumes.share":     {Widget: "resource", Kind: shareKind},
			},
		},
	})

	// StackKind is containers.stack.
	StackKind = store.Define[StackSpec, StackStatus](store.KindInfo{
		Name: "containers.stack", Prefix: "stack", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeServer},
		Title: "Compose stack", Plural: "stacks",
		Description: "A compose stack: the services of a compose file run as containers, with the networks and volumes it describes. " +
			"Named volumes and relative paths are kept in the stack's data directory, so backups cover them. Services' web interfaces can be published through the edge, " +
			"and their images are checked for updates like apps'.",
		Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, PerScope: true, Conflict: ErrNameTaken}},
		Actions: []store.Action{
			{Name: "start", Title: "Start", Summary: "Start the stack", Description: "Starts every service of the stack and keeps them running.", Risk: store.RiskLow, Reversible: true},
			{Name: "stop", Title: "Stop", Summary: "Stop the stack", Description: "Stops every service of the stack, keeping their data, until it is started again.", Risk: store.RiskMedium, Reversible: true},
			{Name: "restart", Title: "Restart", Summary: "Restart the stack", Description: "Stops every service of the stack and starts them again.", Risk: store.RiskMedium},
			{Name: "apply_update", Title: "Update", ChangeTitle: "Update a compose stack's images", Summary: "Update the stack's services to their images' newest versions",
				Description: "Pulls the newest image of every service and starts the services that moved on their new images, after a snapshot of the stack's data while the Backups module is on.",
				Risk:        store.RiskMedium, Long: true, Output: UpdateOutput{}},
			{Name: "roll_back", Title: "Roll back", ChangeTitle: "Roll back a compose stack", Summary: "Go back to the images the stack's services ran before an update",
				Description: "Pins services to the images they ran before, or one service to the digest given, and optionally puts the stack's data back as the snapshot taken before the last update had it, when there is one.",
				Risk:        store.RiskMedium, Reversible: true, Input: RollbackInput{}},
		},
		Risks: store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskHigh},
		UI: store.UIHints{
			Icon: "layers", TitleField: "name", SubtitleField: "description",
			Columns: []store.Column{{Field: "spec.description"}, {Field: "status.phase", Format: "status"}, {Field: "createdAt", Format: "date"}},
			Groups: []store.FieldGroup{
				{Name: "compose", Fields: []string{"name", "description", "compose", "env", "secretEnv", "secretEnvNames"}},
				{Name: "publishing", Fields: []string{"web", "openings"}},
				{Name: "advanced", Fields: []string{"updates", "registry", "acceptRisks", "digests", "dataDir", "stopped", "source"}, Advanced: true},
			},
			Fields: map[string]store.FieldHint{
				"name":              {CreateOnly: true},
				"compose":           {Widget: "code"},
				"dataDir":           {CreateOnly: true, Advanced: true},
				"secretEnv":         {Sensitive: true},
				"registry.password": {Sensitive: true},
				"description":       {Widget: "textarea"},
			},
		},
	})

	// NetworkKind is containers.network.
	NetworkKind = store.Define[NetworkSpec, NetworkStatus](store.KindInfo{
		Name: "containers.network", Prefix: "cnet", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
		Title: "Container network", Plural: "networks",
		Description: "A network apps join: a bridge of its own behind the server, or addresses on the LAN through macvlan or ipvlan, " +
			"for apps that other devices must find there, such as Home Assistant or Pi-hole. LAN networks sit on the server's LAN bridge when it has one. " +
			"An account's networks are bridges in its own Podman.",
		Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, PerScope: true, Conflict: ErrNameTaken}},
		Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskMedium},
		UI: store.UIHints{
			Icon: "network", TitleField: "name", SubtitleField: "driver",
			Columns: []store.Column{{Field: "spec.driver", Format: "badge"}, {Field: "spec.subnet"}, {Field: "status.phase", Format: "status"}},
			Fields:  map[string]store.FieldHint{"name": {CreateOnly: true}, "driver": {CreateOnly: true}, "description": {Widget: "textarea"}},
		},
		Backup: store.Backup{SettingsOnly: true},
	})

	// EngineKind is containers.engine.
	EngineKind = store.Define[EngineSpec, EngineStatus](store.KindInfo{
		Name: "containers.engine", Prefix: "cengine", Scope: store.ScopeServer, Singleton: true,
		Title: "Container engine", Plural: "engines",
		Description: "How the server runs containers: Docker Engine or Podman for its own apps, what the engines keep of logs, the default network, " +
			"the storage pool app data goes in, and how often images are checked and when apps with automatic updates are updated.",
		Actions: []store.Action{
			{Name: "prune", Title: "Remove unused images", ChangeTitle: "Remove a container engine's unused images", Summary: "Remove the images no app uses",
				Description: "Removes the images the server's engine keeps that no container uses and no app keeps to roll back to.", Risk: store.RiskLow},
		},
		Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskMedium},
		UI: store.UIHints{
			Icon: "container", TitleField: "runtime",
			Fields: map[string]store.FieldHint{
				"dataPool": {Widget: "resource", Kind: "storage.pool"},
				"dataPath": {Advanced: true},
			},
		},
		// Images are pulled again; apps keep their data in volumes of their own.
		Backup: store.Backup{SettingsOnly: true},
	})
)

// The kinds' defaults and validation read other resources of the module,
// so they are attached once every kind exists.
func init() {
	AppKind.WithDefaults(defaultApp).WithValidator(validateApp)
	StackKind.WithDefaults(defaultStack).WithValidator(validateStack)
	NetworkKind.WithDefaults(defaultNetwork).WithValidator(validateNetwork)
	EngineKind.WithDefaults(defaultEngine).WithValidator(validateEngine)
}
