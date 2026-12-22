import type { Schemas } from "@/lib/api/client";

export type AppSpec = Schemas["ContainersAppSpec"];
export type AppStatus = Schemas["ContainersAppStatus"];
export type AppPort = Schemas["ContainersAppPort"];
export type AppVolume = Schemas["ContainersAppVolume"];
export type StackSpec = Schemas["ContainersStackSpec"];
export type StackStatus = Schemas["ContainersStackStatus"];
export type StackWeb = Schemas["ContainersStackWeb"];
export type StackOpening = Schemas["ContainersStackOpening"];
export type ContainerState = Schemas["ContainersContainerState"];
export type ComposeSummary = Schemas["ContainersComposeSummary"];
export type ImportedApp = Schemas["ContainersImportedApp"];
export type UpdateCheck = Schemas["ContainersUpdateCheck"];
export type LogLine = Schemas["ContainersLogLine"];
export type ContainerUse = Schemas["ContainersContainerUse"];
export type EngineView = Schemas["ContainersEngineView"];
export type ImageView = Schemas["ContainersImageView"];
export type EngineSpec = Schemas["ContainersEngineSpec"];
export type EngineStatus = Schemas["ContainersEngineStatus"];
export type Warning = Schemas["ContainersWarning"];
export type WebState = Schemas["ContainersWebState"];
export type ComposePort = Schemas["ContainersComposePort"];

/** The module's kinds. */
export const appKind = "containers.app";
export const stackKind = "containers.stack";
export const networkKind = "containers.network";
export const engineKind = "containers.engine";

/** Who an app or a stack belongs to. */
export interface Owner {
  level: "server" | "account";
  id?: string;
}

/** Settings that come with a warning, as acceptRisks names them. */
export type Risk = "privileged" | "docker-socket" | "host-network";

/** The warnings in the order the screens show them. */
export const risks: readonly Risk[] = ["privileged", "docker-socket", "host-network"];

// As the panel checks variables' names.
const varName = /^[A-Za-z_][A-Za-z0-9_.-]{0,127}$/;

/** Variables read from NAME=value lines, and the lines, from 1, that aren't. */
export interface ParsedVars {
  values: Record<string, string>;
  bad: number[];
}

/**
 * Reads NAME=value lines as a .env file has them, as the panel reads secret
 * variables: blank lines and comments are skipped, "export " before a name
 * is dropped, and a value in double quotes is unquoted.
 */
export function parseVars(text: string): ParsedVars {
  const values: Record<string, string> = {};
  const bad: number[] = [];
  text.split(/\r?\n/).forEach((raw, i) => {
    const line = raw.trim();
    if (line === "" || line.startsWith("#")) {
      return;
    }
    const cut = line.indexOf("=");
    const name =
      cut < 0
        ? ""
        : line
            .slice(0, cut)
            .replace(/^export\s+/, "")
            .trim();
    if (!varName.test(name)) {
      bad.push(i + 1);
      return;
    }
    let value = line.slice(cut + 1);
    if (value.startsWith('"') && value.endsWith('"') && value.length >= 2) {
      try {
        value = JSON.parse(value) as string;
      } catch {
        // Kept as written, quotes and all, as the panel keeps it.
      }
    }
    values[name] = value;
  });
  return { values, bad };
}

/** Variables as NAME=value lines, sorted by name. */
export function varLines(values: Readonly<Record<string, string>> | null | undefined): string {
  return Object.keys(values ?? {})
    .sort()
    .map((name) => `${name}=${values?.[name] ?? ""}`)
    .join("\n");
}

/** The warnings an app's settings need accepted. */
export function appRisks(spec: Pick<AppSpec, "privileged" | "dockerSocket" | "network">): Risk[] {
  return risks.filter(
    (risk) =>
      (risk === "privileged" && spec.privileged) ||
      (risk === "docker-socket" && spec.dockerSocket) ||
      (risk === "host-network" && spec.network?.mode === "host"),
  );
}

/** Whether a mount's source is a container engine's socket. */
function engineSocket(mount: string): boolean {
  const source = mount.split(":")[0] ?? "";
  return /(?:^|\/)(?:docker|podman)\.sock$/.test(source);
}

/** The warnings a compose file's services need accepted, as its summary shows them. */
export function composeRisks(summary: ComposeSummary): Risk[] {
  const services = summary.services ?? [];
  return risks.filter(
    (risk) =>
      (risk === "privileged" && services.some((s) => s.privileged)) ||
      (risk === "docker-socket" && services.some((s) => (s.mounts ?? []).some(engineSocket))) ||
      (risk === "host-network" && services.some((s) => s.hostNetwork)),
  );
}

/**
 * A name for an app from its image: the image's last path part without
 * its tag or digest, in small letters, digits and dashes, as app names are.
 */
export function suggestName(image: string): string {
  const path = image.trim().split("@")[0] ?? "";
  const last = path.split("/").pop() ?? "";
  const bare = last.split(":")[0] ?? "";
  return bare
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 40)
    .replace(/-+$/, "");
}

/** Whether a name is one an app or a stack can have. */
export function validName(name: string): boolean {
  return /^[a-z0-9][a-z0-9-]*$/.test(name) && name.length <= 40;
}

/** A digest short enough to read: sha256: and the first twelve characters. */
export function shortDigest(digest: string | undefined): string {
  if (!digest) {
    return "";
  }
  const [algorithm, hex = ""] = digest.split(":");
  return hex ? `${algorithm}:${hex.slice(0, 12)}` : digest;
}

export type Tone = "success" | "warning" | "danger" | "neutral" | "info";

/** How a container's state reads at a glance. */
export function stateTone(state: string | undefined, health?: string): Tone {
  if (health === "unhealthy") {
    return "danger";
  }
  switch (state) {
    case "running":
      return health === "starting" ? "info" : "success";
    case "restarting":
    case "paused":
      return "warning";
    case "dead":
      return "danger";
    default:
      return "neutral";
  }
}

/** The codes of a status that says one of its containers keeps stopping. */
const stoppingCodes = new Set(["containers.restarting", "containers.restarting_said"]);

/**
 * The container an app's or a stack's status says keeps stopping, as its
 * engine keeps starting it again: undefined while none does.
 */
export function stoppingContainer(
  status: { code?: string | null; params?: Record<string, unknown> | null } | null | undefined,
): string | undefined {
  const name = status?.params?.container;
  return status?.code && stoppingCodes.has(status.code) && typeof name === "string"
    ? name
    : undefined;
}

/** A row of the ports an app publishes, as the form edits it. */
export interface PortRow {
  key: string;
  host: string;
  container: string;
  protocol: "tcp" | "udp";
  open: boolean;
  /** The server's address an open port listens on, as typed; every one of the server's when empty. */
  address: string;
  /** The networks the firewall lets reach an open port, as typed; everyone when empty. */
  from: string;
}

// An IPv4 address as the panel reads one: four numbers without leading zeros.
const ipv4Pattern = /^(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(\.(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)){3}$/;

/** The family of an address, or undefined when the text isn't one. */
export function addressFamily(text: string): 4 | 6 | undefined {
  if (ipv4Pattern.test(text)) {
    return 4;
  }
  if (!text.includes(":") || !/^[0-9A-Fa-f:.]+$/.test(text)) {
    return undefined;
  }
  // The URL parser reads IPv6 addresses as the panel does.
  return URL.canParse(`http://[${text}]/`) ? 6 : undefined;
}

/** Whether text is a network, such as 192.168.1.0/24 or 2001:db8::/48, or one address. */
export function validNetwork(text: string): boolean {
  const [address = "", bits, ...rest] = text.split("/");
  const family = addressFamily(address);
  if (family === undefined || rest.length > 0) {
    return false;
  }
  return (
    bits === undefined ||
    (/^(0|[1-9]\d{0,2})$/.test(bits) && Number(bits) <= (family === 4 ? 32 : 128))
  );
}

/** The most networks the firewall lets reach one port, as the panel holds them. */
export const maxNetworks = 16;

/**
 * The networks typed for a port, separated by commas or spaces, and
 * whether any isn't one or there are more than a port may have.
 */
export function parseNetworks(text: string): { values: string[]; bad: boolean } {
  const values = text.split(/[\s,]+/).filter((v) => v !== "");
  return { values, bad: values.length > maxNetworks || !values.every(validNetwork) };
}

/** Networks as the forms show them. */
export function networksText(list: readonly string[] | null | undefined): string {
  return (list ?? []).join(", ");
}

/** A row of an app's volumes, as the form edits it. */
export interface VolumeRow {
  key: string;
  type: "data" | "host" | "tmpfs" | "share";
  /** A data volume's name, or a host volume's directory. */
  name: string;
  source: string;
  /** The file share a share volume mounts, by its ID. */
  share: string;
  /** The folder of that share it mounts, or nothing for all of it. */
  folder: string;
  path: string;
  readOnly: boolean;
  exclude: boolean;
}

/**
 * How the engine checks an app works: with the image's own check, with a
 * shell line, or not at all. A check given as a command rather than a
 * shell line shows as one, and stays a command while its line is kept.
 */
export interface HealthDraft {
  mode: "image" | "shell" | "off";
  shell: string;
  /** How often it runs, in seconds, as typed; the engine's default when empty. */
  interval: string;
}

/** An app as the install form edits it. */
export interface AppDraft {
  name: string;
  image: string;
  description: string;
  ports: PortRow[];
  volumes: VolumeRow[];
  env: string;
  secretEnv: string;
  web: {
    enabled: boolean;
    port: string;
    publish: boolean;
    host: string;
    access: "public" | "panel";
  };
  gpu: boolean;
  policy: "manual" | "notify" | "auto";
  restart: "" | "no" | "always" | "unless-stopped" | "on-failure";
  networkMode: "bridge" | "host" | "network" | "none";
  network: string;
  ipv4: string;
  ipv6: string;
  privileged: boolean;
  dockerSocket: boolean;
  devices: string;
  /** How many CPUs' worth of time it may use, as typed; no limit when empty. */
  cpus: string;
  /** The memory it may use in MB, as typed; no limit when empty. */
  memoryMB: string;
  /** How the engine checks the app works. */
  health: HealthDraft;
  /** The warnings accepted. */
  accepted: Risk[];
  /** A database on the server's database servers, made by the Databases module. */
  database: DatabaseDraft;
  /**
   * How to sign in to the registry of a private image. The password is
   * only what was typed, which goes with the change as a secret.
   */
  registry: { server: string; username: string; password: string };
  /** Settings the form doesn't show, as a template set them, kept as they are. */
  base?: AppSpec;
}

/**
 * An app's database as the form edits it: what it speaks, none when
 * empty, its name, and the app's variables for the connection, one
 * NAME=what per line.
 */
export interface DatabaseDraft {
  family: string;
  name: string;
  env: string;
}

/** What an app's database variables can hold. */
export const databaseFields = ["host", "port", "database", "username", "password", "url"] as const;

/** The families the form offers; an app's other one stays as it is. */
export const databaseFamilies = ["mysql", "postgresql"] as const;

const databaseNamePattern = /^[a-z][a-z0-9_]{0,31}$/;

/** The family an app's database speaks, from its settings. */
function familyOf(db: NonNullable<AppSpec["database"]>): string {
  if (db.family) {
    return db.family;
  }
  switch (db.engine) {
    case "postgresql":
      return "postgresql";
    case "valkey":
    case "memcached":
      return "keyvalue";
    default:
      return "mysql";
  }
}

let rowCount = 0;

/** A key for a new row, unique while the page is open. */
export function rowKey(): string {
  rowCount += 1;
  return `row-${rowCount}`;
}

export function emptyDraft(): AppDraft {
  return {
    name: "",
    image: "",
    description: "",
    ports: [],
    volumes: [],
    env: "",
    secretEnv: "",
    web: { enabled: false, port: "", publish: true, host: "", access: "panel" },
    gpu: false,
    policy: "notify",
    restart: "",
    networkMode: "bridge",
    network: "",
    ipv4: "",
    ipv6: "",
    privileged: false,
    dockerSocket: false,
    devices: "",
    cpus: "",
    memoryMB: "",
    health: { mode: "image", shell: "", interval: "" },
    accepted: [],
    database: { family: "", name: "", env: "" },
    registry: { server: "", username: "", password: "" },
  };
}

/** A health check as the form edits it. */
function healthDraft(h: AppSpec["healthCheck"]): HealthDraft {
  if (!h) {
    return { mode: "image", shell: "", interval: "" };
  }
  if (h.disabled) {
    return { mode: "off", shell: "", interval: "" };
  }
  return {
    mode: "shell",
    shell: h.shell || (h.command ?? []).join(" "),
    interval: h.intervalSeconds ? String(h.intervalSeconds) : "",
  };
}

const volumeTypes = new Set(["data", "host", "tmpfs", "share"]);

/** An app's settings, and the values of its secret variables, as the form edits them. */
export function draftFromSpec(spec: AppSpec, secrets: Record<string, string> = {}): AppDraft {
  const base = emptyDraft();
  const mode = spec.network?.mode;
  const policy = spec.updates?.policy;
  const restart = spec.restart;
  return {
    ...base,
    name: spec.name,
    image: spec.image,
    description: spec.description ?? "",
    ports: (spec.ports ?? []).map((p) => ({
      key: rowKey(),
      host: String(p.host),
      container: String(p.container),
      protocol: p.protocol === "udp" ? "udp" : "tcp",
      open: Boolean(p.open),
      address: p.address ?? "",
      from: networksText(p.from),
    })),
    volumes: (spec.volumes ?? []).map((v) => {
      const type = volumeTypes.has(v.type ?? "") ? (v.type as VolumeRow["type"]) : "data";
      return {
        key: rowKey(),
        type,
        name: v.name ?? "",
        source: v.source ?? "",
        share: v.share ?? "",
        folder: v.folder ?? "",
        path: v.path,
        readOnly: Boolean(v.readOnly),
        exclude: Boolean(v.excludeFromBackups),
      };
    }),
    env: varLines(spec.env),
    secretEnv: varLines(secrets),
    web: spec.web
      ? {
          enabled: true,
          port: String(spec.web.port),
          publish: Boolean(spec.web.publish),
          host: spec.web.host ?? "",
          access: spec.web.access === "public" ? "public" : "panel",
        }
      : base.web,
    gpu: Boolean(spec.gpu),
    policy: policy === "manual" || policy === "auto" ? policy : "notify",
    restart: restart ?? "",
    networkMode: mode === "host" || mode === "network" || mode === "none" ? mode : "bridge",
    network: spec.network?.network ?? "",
    ipv4: spec.network?.ipv4 ?? "",
    ipv6: spec.network?.ipv6 ?? "",
    privileged: Boolean(spec.privileged),
    dockerSocket: Boolean(spec.dockerSocket),
    devices: (spec.devices ?? []).join("\n"),
    cpus: spec.resources?.cpus ? String(spec.resources.cpus) : "",
    memoryMB: spec.resources?.memoryMB ? String(spec.resources.memoryMB) : "",
    health: healthDraft(spec.healthCheck),
    accepted: (spec.acceptRisks ?? []).filter((r): r is Risk => risks.includes(r as Risk)),
    registry: {
      server: spec.registry?.server ?? "",
      username: spec.registry?.username ?? "",
      password: "",
    },
    database: spec.database
      ? {
          family: familyOf(spec.database),
          name: spec.database.name,
          env: varLines(spec.database.env),
        }
      : base.database,
    base: spec,
  };
}

/** The ports an account's apps and stacks publish on the server. */
export const accountPorts = { first: 57000, last: 61999 } as const;

/** The range as messages show it: ports read without separators. */
export const accountPortRange = {
  first: String(accountPorts.first),
  last: String(accountPorts.last),
};

/** Whether an account's app may publish a host port. */
export function accountPort(port: number): boolean {
  return port >= accountPorts.first && port <= accountPorts.last;
}

/** A port number from what was typed, or undefined when it isn't one. */
export function portNumber(text: string): number | undefined {
  const n = Number(text.trim());
  return Number.isInteger(n) && n >= 1 && n <= 65535 ? n : undefined;
}

/** A count of CPUs from what was typed, such as 1.5, or undefined when it isn't one. */
export function cpuCount(text: string): number | undefined {
  const n = Number(text.trim().replace(",", "."));
  return Number.isFinite(n) && n > 0 && n <= 1024 ? n : undefined;
}

/** A whole number above zero from what was typed, or undefined when it isn't one. */
export function wholeNumber(text: string): number | undefined {
  const n = Number(text.trim());
  return Number.isInteger(n) && n > 0 && n <= 1 << 30 ? n : undefined;
}

/**
 * The resources an app may use, from the form's limits, keeping what the
 * form doesn't show.
 */
function resourcesOf(draft: AppDraft, kept: AppSpec["resources"]): AppSpec["resources"] {
  const out = { ...(kept ?? {}) };
  const cpus = cpuCount(draft.cpus);
  const memory = wholeNumber(draft.memoryMB);
  if (cpus === undefined) {
    delete out.cpus;
  } else {
    out.cpus = cpus;
  }
  if (memory === undefined) {
    delete out.memoryMB;
  } else {
    out.memoryMB = memory;
  }
  return out;
}

/**
 * The health check from the form's, keeping a check given as a command
 * while its line is as the form showed it, and the timings the form
 * doesn't show.
 */
function healthOf(draft: HealthDraft, kept: AppSpec["healthCheck"]): AppSpec["healthCheck"] {
  switch (draft.mode) {
    case "image":
      return undefined;
    case "off":
      return { disabled: true };
  }
  const interval = wholeNumber(draft.interval);
  const {
    disabled: _off,
    shell: _shell,
    command: _command,
    intervalSeconds: _every,
    ...timings
  } = kept ?? {};
  const line = draft.shell.trim();
  const command = kept?.command?.length && !kept.shell && kept.command.join(" ") === line;
  return {
    ...timings,
    ...(command ? { command: kept?.command ?? [] } : { shell: line }),
    ...(interval !== undefined ? { intervalSeconds: interval } : {}),
  };
}

/** What is wrong with a draft before the panel looks at it, by field. */
export interface DraftProblems {
  name?: "missing" | "invalid";
  image?: "missing";
  ports: number[];
  /** Open ports whose address isn't one. */
  addresses: number[];
  /** Open ports whose networks aren't all networks. */
  from: number[];
  volumes: number[];
  env: number[];
  secretEnv: number[];
  webPort?: boolean;
  cpus?: boolean;
  memoryMB?: boolean;
  health?: "missing" | "interval";
  /** A database name that can't be one, or variables' lines that don't say what they hold. */
  database?: "name";
  databaseEnv: number[];
  /** A registry named without who signs in to it. */
  registry?: boolean;
  risks: Risk[];
}

/** Whether a draft's problems leave nothing to fix. */
export function draftOK(p: DraftProblems): boolean {
  return (
    !p.name &&
    !p.image &&
    p.ports.length === 0 &&
    p.addresses.length === 0 &&
    p.from.length === 0 &&
    p.volumes.length === 0 &&
    p.env.length === 0 &&
    p.secretEnv.length === 0 &&
    !p.webPort &&
    !p.cpus &&
    !p.memoryMB &&
    !p.health &&
    !p.database &&
    p.databaseEnv.length === 0 &&
    !p.registry &&
    p.risks.length === 0
  );
}

/** The lines of an app's database variables that don't name what they hold. */
function databaseEnvProblems(text: string): number[] {
  const { values, bad } = parseVars(text);
  const wrong = new Set(bad);
  text.split(/\r?\n/).forEach((raw, i) => {
    const line = raw.trim();
    const cut = line.indexOf("=");
    if (line === "" || line.startsWith("#") || cut < 0) {
      return;
    }
    const name = line.slice(0, cut).trim();
    if (name in values && !(databaseFields as readonly string[]).includes(values[name] ?? "")) {
      wrong.add(i + 1);
    }
  });
  return [...wrong].sort((a, b) => a - b);
}

/** Checks a draft as far as the form can: the panel checks the rest. */
/**
 * Whether a volume row names what it mounts as its type asks: a data
 * volume's name, a directory of the server, or a share.
 */
export function volumeSourceOK(v: VolumeRow): boolean {
  switch (v.type) {
    case "data":
      return v.name.trim() !== "";
    case "host":
      return v.source.startsWith("/");
    case "share":
      return v.share !== "";
    default:
      return true;
  }
}

/** Whether a volume row's path in the container is an absolute one. */
export function volumePathOK(v: VolumeRow): boolean {
  return v.path.startsWith("/");
}

export function checkDraft(draft: AppDraft): DraftProblems {
  const name = draft.name.trim();
  const spec = {
    privileged: draft.privileged,
    dockerSocket: draft.dockerSocket,
    network: { mode: draft.networkMode },
  };
  return {
    ...(name === ""
      ? { name: "missing" as const }
      : validName(name)
        ? {}
        : { name: "invalid" as const }),
    ...(draft.image.trim() === "" ? { image: "missing" as const } : {}),
    ports: draft.ports.flatMap((p, i) =>
      portNumber(p.host) === undefined || portNumber(p.container) === undefined ? [i] : [],
    ),
    addresses: draft.ports.flatMap((p, i) =>
      p.open && p.address.trim() !== "" && addressFamily(p.address.trim()) === undefined ? [i] : [],
    ),
    from: draft.ports.flatMap((p, i) => (p.open && parseNetworks(p.from).bad ? [i] : [])),
    volumes: draft.volumes.flatMap((v, i) => (!volumePathOK(v) || !volumeSourceOK(v) ? [i] : [])),
    env: parseVars(draft.env).bad,
    secretEnv: parseVars(draft.secretEnv).bad,
    ...(draft.web.enabled && portNumber(draft.web.port) === undefined ? { webPort: true } : {}),
    ...(draft.registry.server.trim() !== "" && draft.registry.username.trim() === ""
      ? { registry: true }
      : {}),
    ...(draft.cpus.trim() !== "" && cpuCount(draft.cpus) === undefined ? { cpus: true } : {}),
    ...(draft.memoryMB.trim() !== "" && wholeNumber(draft.memoryMB) === undefined
      ? { memoryMB: true }
      : {}),
    ...(draft.health.mode === "shell" && draft.health.shell.trim() === ""
      ? { health: "missing" as const }
      : draft.health.mode === "shell" &&
          draft.health.interval.trim() !== "" &&
          wholeNumber(draft.health.interval) === undefined
        ? { health: "interval" as const }
        : {}),
    ...(draft.database.family !== "" && !databaseNamePattern.test(draft.database.name.trim())
      ? { database: "name" as const }
      : {}),
    databaseEnv: draft.database.family === "" ? [] : databaseEnvProblems(draft.database.env),
    risks: appRisks(spec).filter((r) => !draft.accepted.includes(r)),
  };
}

/** Lines of text as a list, without blank ones. */
function lines(text: string): string[] {
  return text
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter((l) => l !== "");
}

/**
 * The app's settings from a draft, keeping what the form doesn't show as
 * the template or the earlier settings had it, and the values of its
 * secret variables, which go with the change apart from its settings.
 */
export function specFromDraft(
  draft: AppDraft,
  forAccount = false,
): { spec: AppSpec; secretEnv?: string; registryPassword?: string } {
  const {
    secretEnv: _secret,
    secretEnvNames: _names,
    acceptRisks: _risks,
    ...kept
  } = draft.base ?? ({} as Partial<AppSpec>);
  const secrets = parseVars(draft.secretEnv).values;
  const secretNames = Object.keys(secrets).sort();
  const env = parseVars(draft.env).values;
  const networkMode = forAccount && draft.networkMode === "host" ? "bridge" : draft.networkMode;
  const privileged = !forAccount && draft.privileged;
  const dockerSocket = !forAccount && draft.dockerSocket;
  const network = {
    ...(kept.network ?? {}),
    mode: networkMode,
    ...(networkMode === "network" && draft.network ? { network: draft.network } : {}),
  };
  // Fixed addresses are the form's, an emptied one taken away.
  delete network.ipv4;
  delete network.ipv6;
  if (networkMode === "network") {
    if (draft.ipv4.trim()) {
      network.ipv4 = draft.ipv4.trim();
    }
    if (draft.ipv6.trim()) {
      network.ipv6 = draft.ipv6.trim();
    }
  } else {
    delete network.network;
  }
  const webPort = portNumber(draft.web.port);
  const accepted = appRisks({ privileged, dockerSocket, network }).filter((r) =>
    draft.accepted.includes(r),
  );
  const devices = forAccount ? [] : lines(draft.devices);
  const spec: AppSpec = {
    ...kept,
    name: draft.name.trim(),
    image: draft.image.trim(),
    ...(draft.description.trim() ? { description: draft.description.trim() } : {}),
    ports: draft.ports.flatMap((p) => {
      const host = portNumber(p.host);
      const container = portNumber(p.container);
      if (host === undefined || container === undefined) {
        return [];
      }
      const old = kept.ports?.find((o) => o.container === container && o.host === host);
      // A port the firewall keeps closed lets nobody in, so it names no networks.
      const from = p.open ? parseNetworks(p.from).values : [];
      const port: AppPort = {
        ...(old ?? {}),
        host,
        container,
        protocol: p.protocol,
        open: p.open,
        from,
      };
      // A closed port listens on the loopback address, so another address
      // means nothing for it.
      const address = p.address.trim();
      if (address !== "" && (p.open || loopback(address))) {
        port.address = address;
      } else {
        delete port.address;
      }
      return [port];
    }),
    volumes: draft.volumes.map((v) => {
      const old = kept.volumes?.find((o) => o.path === v.path);
      const volume: AppVolume = {
        ...(old ?? {}),
        type: v.type,
        path: v.path.trim(),
        ...(v.readOnly ? { readOnly: true } : { readOnly: false }),
      };
      // People type a folder as its path from the share or as a folder of
      // it, with slashes around it or none.
      const folder = v.folder.trim().replace(/^\/+|\/+$/g, "");
      if (v.type !== "share") {
        delete volume.share;
      }
      if (v.type === "share" && folder) {
        volume.folder = folder;
      } else {
        delete volume.folder;
      }
      if (v.type === "data") {
        volume.name = v.name.trim();
        volume.excludeFromBackups = v.exclude;
        delete volume.source;
      } else if (v.type === "host") {
        volume.source = v.source.trim();
        delete volume.name;
        delete volume.excludeFromBackups;
      } else if (v.type === "share") {
        volume.share = v.share;
        delete volume.name;
        delete volume.source;
        delete volume.excludeFromBackups;
      }
      return volume;
    }),
    env,
    ...(secretNames.length > 0 ? { secretEnvNames: secretNames } : {}),
    network,
    gpu: !forAccount && draft.gpu,
    devices,
    privileged,
    dockerSocket,
    ...(accepted.length > 0 ? { acceptRisks: accepted } : {}),
    updates: { ...(kept.updates ?? {}), policy: draft.policy },
    resources: resourcesOf(draft, kept.resources),
    ...(draft.restart ? { restart: draft.restart } : {}),
  };
  if (!draft.restart) {
    delete spec.restart;
  }
  if (!draft.description.trim()) {
    delete spec.description;
  }
  // The password saved stays with its registry until another is typed.
  const server = draft.registry.server.trim();
  if (server) {
    const password = kept.registry?.server === server ? kept.registry.password : undefined;
    spec.registry = {
      server,
      username: draft.registry.username.trim(),
      ...(password ? { password } : {}),
    };
  } else {
    delete spec.registry;
  }
  const health = healthOf(draft.health, kept.healthCheck);
  if (health) {
    spec.healthCheck = health;
  } else {
    delete spec.healthCheck;
  }
  if (draft.web.enabled && webPort !== undefined) {
    spec.web = {
      ...(kept.web ?? {}),
      port: webPort,
      publish: draft.web.publish,
      access: draft.web.access,
      ...(draft.web.host.trim() ? { host: draft.web.host.trim() } : {}),
    };
    if (!draft.web.host.trim()) {
      delete spec.web.host;
    }
  } else {
    delete spec.web;
  }
  const db = draft.database;
  if (db.family !== "") {
    const old = kept.database;
    const env = parseVars(db.env).values;
    // The database made already stays the app's while it keeps its name
    // and what it speaks.
    spec.database = {
      ...(old && old.name === db.name.trim() && familyOf(old) === db.family ? old : {}),
      name: db.name.trim(),
      family: db.family as NonNullable<AppSpec["database"]>["family"],
      env,
    };
    if (Object.keys(env).length === 0) {
      delete spec.database.env;
    }
  } else {
    delete spec.database;
  }
  const out = compact(spec);
  out.ports = spec.ports?.map(compact);
  out.volumes = spec.volumes?.map(compact);
  const done = compact(out);
  return {
    spec: done,
    ...(secretNames.length > 0 ? { secretEnv: draft.secretEnv } : {}),
    ...(server && draft.registry.password !== ""
      ? { registryPassword: draft.registry.password }
      : {}),
  };
}

/**
 * Settings without the values that ask for nothing, as the panel keeps
 * them: false, empty text, empty lists and empty maps. Leaving them out
 * keeps a change's preview to what the person changed.
 */
export function compact<T extends object>(value: T): T {
  const out: Record<string, unknown> = {};
  for (const [key, v] of Object.entries(value)) {
    if (v === false || v === undefined || v === null || v === "") {
      continue;
    }
    if (Array.isArray(v) ? v.length === 0 : typeof v === "object" && Object.keys(v).length === 0) {
      continue;
    }
    out[key] = v;
  }
  return out as T;
}

/** The scope of an owner, as the panel takes it. */
export function scopeOf(owner: Owner): { level: string; id?: string } {
  return owner.level === "server" ? { level: "server" } : { level: "account", id: owner.id ?? "" };
}

/** Where a stack's service's web interface may be, from what its compose file publishes. */
export function webChoices(summary: ComposeSummary): { service: string; port: number }[] {
  return (summary.services ?? []).flatMap((s) =>
    (s.webPorts ?? []).map((port) => ({ service: s.name, port })),
  );
}

/** A port a compose file publishes, as compose writes it: address:host:container/protocol. */
export function portLabel(p: ComposePort): string {
  const address = p.hostIp ? `${p.hostIp.includes(":") ? `[${p.hostIp}]` : p.hostIp}:` : "";
  return `${address}${p.host}:${p.container}/${p.protocol}`;
}

/** Whether an address is one of the server's loopback addresses, which only the server reaches. */
function loopback(address: string | undefined): boolean {
  return address !== undefined && (address === "::1" || address.startsWith("127."));
}

/**
 * The ports a compose file publishes on the server that the firewall may
 * open, which leaves out those on the server's loopback address: only the
 * server reaches them.
 */
export function publishedPorts(summary: ComposeSummary): { port: number; protocol: string }[] {
  const seen = new Set<string>();
  const out: { port: number; protocol: string }[] = [];
  for (const s of summary.services ?? []) {
    for (const p of s.ports ?? []) {
      const key = `${p.host}/${p.protocol}`;
      if (loopback(p.hostIp) || seen.has(key)) {
        continue;
      }
      seen.add(key);
      out.push({ port: p.host, protocol: p.protocol });
    }
  }
  return out;
}

/** A published web interface of a stack's service, as the form edits it. */
export interface WebChoice {
  publish: boolean;
  host: string;
  access: "public" | "panel";
}

/** The web interfaces a stack publishes, as the form edits them, by service:port. */
export function webChoicesOf(spec: StackSpec): Record<string, WebChoice> {
  const out: Record<string, WebChoice> = {};
  for (const w of spec.web ?? []) {
    out[`${w.service}:${w.port}`] = {
      publish: Boolean(w.publish),
      host: w.host ?? "",
      access: w.access === "public" ? "public" : "panel",
    };
  }
  return out;
}

/** A port of a stack as the form edits it: whether the firewall opens it, and to whom. */
export interface OpeningChoice {
  open: boolean;
  /** The networks it lets in, as typed; everyone when empty. */
  from: string;
}

/** The ports a stack opens in the firewall, as the form edits them, by port/protocol. */
export function openingsOf(spec: StackSpec): Record<string, OpeningChoice> {
  return Object.fromEntries(
    (spec.openings ?? []).map((o) => [
      `${o.port}/${o.protocol ?? "tcp"}`,
      { open: true, from: networksText(o.from) },
    ]),
  );
}

/**
 * The ports the compose file publishes, by port/protocol, that are open
 * to networks that aren't all networks.
 */
export function badOpenings(
  summary: ComposeSummary,
  openings: Readonly<Record<string, OpeningChoice>>,
): string[] {
  return publishedPorts(summary).flatMap((p) => {
    const key = `${p.port}/${p.protocol}`;
    const choice = openings[key];
    return choice?.open && parseNetworks(choice.from).bad ? [key] : [];
  });
}

/**
 * The web interfaces to publish, from what the compose file publishes,
 * keeping what the stack had for each service and port: its host name and
 * the local port the edge reaches it at.
 */
export function stackWeb(
  summary: ComposeSummary,
  web: Readonly<Record<string, WebChoice>>,
  before: StackSpec["web"] = [],
): NonNullable<StackSpec["web"]> {
  return webChoices(summary).flatMap(({ service, port }) => {
    const choice = web[`${service}:${port}`];
    if (!choice?.publish) {
      return [];
    }
    const old = (before ?? []).find((w) => w.service === service && w.port === port);
    const host = choice.host.trim();
    const out = {
      ...(old ?? {}),
      service,
      port,
      publish: true,
      access: choice.access,
      ...(host ? { host } : {}),
    };
    if (!host) {
      delete out.host;
    }
    return [out];
  });
}

/**
 * The ports to open in the firewall, from what the compose file
 * publishes, each with the networks it lets in.
 */
export function stackOpenings(
  summary: ComposeSummary,
  openings: Readonly<Record<string, OpeningChoice>>,
  before: StackSpec["openings"] = [],
): NonNullable<StackSpec["openings"]> {
  return publishedPorts(summary).flatMap((p) => {
    const choice = openings[`${p.port}/${p.protocol}`];
    if (!choice?.open) {
      return [];
    }
    const protocol = p.protocol === "udp" ? "udp" : "tcp";
    const old = (before ?? []).find((o) => o.port === p.port && (o.protocol ?? "tcp") === protocol);
    const out: StackOpening = { ...(old ?? {}), port: p.port, protocol };
    const from = parseNetworks(choice.from).values;
    if (from.length > 0) {
      out.from = from;
    } else {
      delete out.from;
    }
    return [out];
  });
}
