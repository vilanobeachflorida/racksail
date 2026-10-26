import { describe, expect, it } from "vitest";
import { appendLines } from "./logs-tab";
import { selectKey } from "./messages";
import {
  type AppSpec,
  appRisks,
  type ComposeSummary,
  checkDraft,
  composeRisks,
  draftFromSpec,
  draftOK,
  emptyDraft,
  parseVars,
  portLabel,
  publishedPorts,
  shortDigest,
  specFromDraft,
  stateTone,
  suggestName,
  validName,
  varLines,
  webChoices,
} from "./model";

describe("variables", () => {
  it("are read from NAME=value lines as a .env file has them", () => {
    const parsed = parseVars(
      [
        "# the time zone",
        "TZ=Europe/Lisbon",
        "",
        "export PUID=1000",
        'GREETING="hello\\nworld"',
        "EMPTY=",
        "WITH_EQUALS=a=b",
        "not a variable",
        "1BAD=x",
      ].join("\n"),
    );
    expect(parsed.values).toEqual({
      TZ: "Europe/Lisbon",
      PUID: "1000",
      GREETING: "hello\nworld",
      EMPTY: "",
      WITH_EQUALS: "a=b",
    });
    expect(parsed.bad).toEqual([8, 9]);
  });

  it("are written back as sorted lines", () => {
    expect(varLines({ TZ: "UTC", A: "1" })).toBe("A=1\nTZ=UTC");
    expect(varLines(undefined)).toBe("");
  });
});

describe("warnings", () => {
  it("are needed for privileges, the engine's socket and the server's own network", () => {
    expect(appRisks({ privileged: true, dockerSocket: true, network: { mode: "host" } })).toEqual([
      "privileged",
      "docker-socket",
      "host-network",
    ]);
    expect(appRisks({ network: { mode: "bridge" } })).toEqual([]);
  });

  it("are found in what a compose file's services ask for", () => {
    expect(
      composeRisks({
        services: [
          { name: "web", image: "nginx", mounts: ["/var/run/docker.sock:/var/run/docker.sock"] },
          { name: "agent", image: "portainer/agent", hostNetwork: true },
          { name: "db", image: "postgres:17", mounts: ["data:/var/lib/postgresql/data"] },
        ],
      }),
    ).toEqual(["docker-socket", "host-network"]);
    expect(
      composeRisks({ services: [{ name: "x", image: "x", mounts: ["/srv/docker.socket:/a"] }] }),
    ).toEqual([]);
  });

  it("have select keys without dashes", () => {
    expect(selectKey("docker-socket")).toBe("dockerSocket");
    expect(selectKey("unless-stopped")).toBe("unlessStopped");
    expect(selectKey("privileged")).toBe("privileged");
  });
});

describe("names", () => {
  it("are suggested from the image", () => {
    expect(suggestName("jellyfin/jellyfin:10.10")).toBe("jellyfin");
    expect(suggestName("ghcr.io/home-assistant/home-assistant:stable")).toBe("home-assistant");
    expect(suggestName("lscr.io/linuxserver/Plex_Media@sha256:abc")).toBe("plex-media");
    expect(suggestName("localhost:5000/my_app")).toBe("my-app");
    expect(suggestName("")).toBe("");
  });

  it("are small letters, digits and dashes", () => {
    expect(validName("nextcloud-2")).toBe(true);
    expect(validName("-web")).toBe(false);
    expect(validName("Web")).toBe(false);
    expect(validName("a".repeat(41))).toBe(false);
  });
});

describe("display", () => {
  it("shortens digests", () => {
    expect(shortDigest(`sha256:${"a".repeat(64)}`)).toBe("sha256:aaaaaaaaaaaa");
    expect(shortDigest(undefined)).toBe("");
  });

  it("gives states a tone", () => {
    expect(stateTone("running")).toBe("success");
    expect(stateTone("running", "unhealthy")).toBe("danger");
    expect(stateTone("running", "starting")).toBe("info");
    expect(stateTone("restarting")).toBe("warning");
    expect(stateTone("exited")).toBe("neutral");
  });

  it("keeps at most the last lines of output, numbered on", () => {
    const line = (text: string) => ({
      time: "2026-10-19T10:00:00Z",
      stream: "stdout" as const,
      text,
    });
    const kept = appendLines([], [line("a"), line("b")]);
    expect(kept.map((l) => l.seq)).toEqual([1, 2]);
    const more = appendLines(kept, [line("c")]);
    expect(more.map((l) => [l.seq, l.text])).toEqual([
      [1, "a"],
      [2, "b"],
      [3, "c"],
    ]);
    const many = appendLines(
      [],
      Array.from({ length: 2500 }, (_, i) => line(String(i))),
    );
    expect(many).toHaveLength(2000);
    expect(many[0]?.text).toBe("500");
  });
});

describe("compose summaries", () => {
  const summary: ComposeSummary = {
    services: [
      {
        name: "app",
        image: "nextcloud",
        ports: [
          { host: 8080, container: 80, protocol: "tcp" },
          { host: 8080, container: 80, protocol: "tcp" },
        ],
        webPorts: [80],
      },
      {
        name: "turn",
        image: "coturn",
        ports: [
          { host: 3478, container: 3478, protocol: "udp" },
          { hostIp: "127.0.0.1", host: 9000, container: 9000, protocol: "tcp" },
          { hostIp: "::1", host: 9001, container: 9001, protocol: "tcp" },
        ],
      },
    ],
  };

  it("offer the web interfaces and the ports to open", () => {
    expect(webChoices(summary)).toEqual([{ service: "app", port: 80 }]);
    // Ports on the loopback address are the server's alone, so there's
    // nothing to open.
    expect(publishedPorts(summary)).toEqual([
      { port: 8080, protocol: "tcp" },
      { port: 3478, protocol: "udp" },
    ]);
  });

  it("write ports as compose does", () => {
    expect(summary.services?.[1]?.ports?.map(portLabel)).toEqual([
      "3478:3478/udp",
      "127.0.0.1:9000:9000/tcp",
      "[::1]:9001:9001/tcp",
    ]);
  });
});

describe("the app form's draft", () => {
  it("checks what it can before the panel does", () => {
    const draft = {
      ...emptyDraft(),
      name: "Bad Name",
      ports: [
        { key: "a", host: "8080", container: "70000", protocol: "tcp" as const, open: false },
      ],
      volumes: [
        {
          key: "b",
          type: "host" as const,
          name: "",
          source: "media",
          share: "",
          path: "/media",
          readOnly: true,
          exclude: false,
        },
      ],
      env: "TZ=UTC\noops",
      web: { enabled: true, port: "", publish: true, host: "", access: "panel" as const },
      privileged: true,
    };
    const problems = checkDraft(draft);
    expect(problems).toEqual({
      name: "invalid",
      image: "missing",
      ports: [0],
      volumes: [0],
      env: [2],
      secretEnv: [],
      webPort: true,
      databaseEnv: [],
      risks: ["privileged"],
    });
    expect(draftOK(problems)).toBe(false);
    expect(draftOK(checkDraft({ ...emptyDraft(), name: "web", image: "nginx" }))).toBe(true);
  });

  it("becomes an app's settings and its secret variables", () => {
    const draft = {
      ...emptyDraft(),
      name: " jellyfin ",
      image: "jellyfin/jellyfin:10.10",
      ports: [{ key: "a", host: "8096", container: "8096", protocol: "tcp" as const, open: true }],
      volumes: [
        {
          key: "b",
          type: "data" as const,
          name: "config",
          source: "",
          share: "",
          path: "/config",
          readOnly: false,
          exclude: false,
        },
        {
          key: "c",
          type: "host" as const,
          name: "",
          source: "/mnt/media",
          share: "",
          path: "/media",
          readOnly: true,
          exclude: false,
        },
      ],
      env: "TZ=UTC",
      secretEnv: "API_KEY=s3cret",
      web: { enabled: true, port: "8096", publish: true, host: "", access: "panel" as const },
      gpu: true,
      privileged: true,
      accepted: ["privileged" as const, "docker-socket" as const],
    };
    const { spec, secretEnv } = specFromDraft(draft);
    expect(spec).toEqual({
      name: "jellyfin",
      image: "jellyfin/jellyfin:10.10",
      ports: [{ host: 8096, container: 8096, protocol: "tcp", open: true }],
      volumes: [
        { type: "data", path: "/config", name: "config" },
        { type: "host", path: "/media", readOnly: true, source: "/mnt/media" },
      ],
      env: { TZ: "UTC" },
      secretEnvNames: ["API_KEY"],
      network: { mode: "bridge" },
      gpu: true,
      privileged: true,
      acceptRisks: ["privileged"],
      updates: { policy: "notify" },
      web: { port: 8096, publish: true, access: "panel" },
    });
    expect(secretEnv).toBe("API_KEY=s3cret");
  });

  it("leaves out for an account what only the server's apps may have", () => {
    const { spec } = specFromDraft({
      ...emptyDraft(),
      name: "web",
      image: "nginx",
      gpu: true,
      privileged: true,
      dockerSocket: true,
      networkMode: "host",
      devices: "/dev/ttyUSB0",
      accepted: ["privileged", "docker-socket", "host-network"],
    });
    expect(spec.privileged).toBe(true);
    const account = specFromDraft(
      {
        ...emptyDraft(),
        name: "web",
        image: "nginx",
        gpu: true,
        privileged: true,
        dockerSocket: true,
        networkMode: "host",
        devices: "/dev/ttyUSB0",
        accepted: ["privileged", "docker-socket", "host-network"],
      },
      true,
    ).spec;
    // What asks for nothing is left out, as the panel keeps it.
    expect(account).toEqual({
      name: "web",
      image: "nginx",
      network: { mode: "bridge" },
      updates: { policy: "notify" },
    });
  });

  it("limits the app and checks its health as asked", () => {
    const draft = {
      ...emptyDraft(),
      name: "web",
      image: "nginx",
      cpus: "1,5",
      memoryMB: "2048",
      health: { mode: "shell" as const, shell: " curl -f http://localhost/ ", interval: "60" },
    };
    expect(draftOK(checkDraft(draft))).toBe(true);
    expect(specFromDraft(draft).spec).toMatchObject({
      resources: { cpus: 1.5, memoryMB: 2048 },
      healthCheck: { shell: "curl -f http://localhost/", intervalSeconds: 60 },
    });
    expect(
      checkDraft({
        ...draft,
        cpus: "0",
        memoryMB: "lots",
        health: { mode: "shell", shell: "", interval: "" },
      }),
    ).toMatchObject({ cpus: true, memoryMB: true, health: "missing" });
    expect(
      checkDraft({ ...draft, health: { mode: "shell", shell: "true", interval: "often" } }).health,
    ).toBe("interval");
    // None turns the image's own check off; the image's own leaves it be.
    expect(
      specFromDraft({ ...draft, health: { mode: "off", shell: "", interval: "" } }).spec
        .healthCheck,
    ).toEqual({ disabled: true });
    expect(
      specFromDraft({
        ...draft,
        cpus: "",
        memoryMB: "",
        health: { mode: "image", shell: "", interval: "" },
      }).spec,
    ).not.toHaveProperty("healthCheck");
  });

  it("gives the app fixed addresses on its network, and takes an emptied one away", () => {
    const spec = {
      name: "ha",
      image: "ghcr.io/home-assistant/home-assistant:stable",
      network: {
        mode: "network" as const,
        network: "cnet_01jq0000000000000000000001",
        ipv4: "192.168.1.40",
        dns: ["192.168.1.1"],
      },
    };
    const draft = draftFromSpec(spec);
    expect(specFromDraft({ ...draft, ipv6: "fd00:1::40" }).spec.network).toEqual({
      mode: "network",
      network: "cnet_01jq0000000000000000000001",
      ipv4: "192.168.1.40",
      ipv6: "fd00:1::40",
      dns: ["192.168.1.1"],
    });
    expect(specFromDraft({ ...draft, ipv4: "" }).spec.network).toEqual({
      mode: "network",
      network: "cnet_01jq0000000000000000000001",
      dns: ["192.168.1.1"],
    });
    // An emptied description goes too.
    const described = draftFromSpec({ ...spec, description: "Lights and sensors" });
    expect(specFromDraft({ ...described, description: " " }).spec).not.toHaveProperty(
      "description",
    );
    expect(specFromDraft({ ...draft, networkMode: "bridge" }).spec.network).toEqual({
      mode: "bridge",
      dns: ["192.168.1.1"],
    });
  });

  it("keeps a check given as a command while its line stays as it was", () => {
    const spec = {
      name: "db",
      image: "postgres:16",
      resources: { cpus: 2, pids: 200 },
      healthCheck: { command: ["pg_isready", "-U", "app"], retries: 5, timeoutSeconds: 3 },
    };
    const draft = draftFromSpec(spec);
    expect(draft).toMatchObject({
      cpus: "2",
      memoryMB: "",
      health: { mode: "shell", shell: "pg_isready -U app", interval: "" },
    });
    expect(specFromDraft(draft).spec).toMatchObject({
      resources: { cpus: 2, pids: 200 },
      healthCheck: { command: ["pg_isready", "-U", "app"], retries: 5, timeoutSeconds: 3 },
    });
    // Once the line changes, it is a shell line, with the timings kept.
    const changed = specFromDraft({
      ...draft,
      cpus: "",
      health: { ...draft.health, shell: "pg_isready -U app -d app" },
    }).spec;
    expect(changed.healthCheck).toEqual({
      shell: "pg_isready -U app -d app",
      retries: 5,
      timeoutSeconds: 3,
    });
    expect(changed.resources).toEqual({ pids: 200 });
  });

  it("keeps what a template set that the form doesn't show", () => {
    const draft = draftFromSpec(
      {
        name: "plex",
        image: "plexinc/pms-docker",
        command: ["--verbose"],
        capAdd: ["NET_ADMIN"],
        source: "Unraid template Plex-Media-Server",
        healthCheck: { shell: "curl -f http://localhost:32400/identity" },
        ports: [{ name: "web", host: 32400, container: 32400, protocol: "tcp" }],
        volumes: [{ type: "data", name: "config", path: "/config", excludeFromBackups: true }],
        web: { port: 32400, publish: true, access: "public", path: "/web" },
        updates: { policy: "auto", keepImages: 3 },
        restart: "always",
        network: { mode: "bridge", dns: ["1.1.1.1"] },
      },
      { PLEX_CLAIM: "claim-1" },
    );
    expect(draft).toMatchObject({
      name: "plex",
      secretEnv: "PLEX_CLAIM=claim-1",
      policy: "auto",
      restart: "always",
      web: { enabled: true, port: "32400", access: "public" },
    });
    const { spec, secretEnv } = specFromDraft(draft);
    expect(spec).toMatchObject({
      command: ["--verbose"],
      capAdd: ["NET_ADMIN"],
      source: "Unraid template Plex-Media-Server",
      healthCheck: { shell: "curl -f http://localhost:32400/identity" },
      ports: [{ name: "web", host: 32400, container: 32400, protocol: "tcp" }],
      volumes: [{ type: "data", name: "config", path: "/config", excludeFromBackups: true }],
      web: { port: 32400, publish: true, access: "public", path: "/web" },
      updates: { policy: "auto", keepImages: 3 },
      restart: "always",
      network: { mode: "bridge", dns: ["1.1.1.1"] },
      secretEnvNames: ["PLEX_CLAIM"],
    });
    expect(secretEnv).toBe("PLEX_CLAIM=claim-1");
  });
});

describe("an app's database in the form", () => {
  const spec = {
    name: "nextcloud",
    image: "nextcloud:30",
    database: {
      name: "nextcloud",
      family: "mysql",
      engine: "mariadb",
      id: "db_01jq0000000000000000000001",
      env: { MYSQL_HOST: "host" },
    },
  } as AppSpec;

  it("keeps the database made while its name and what it speaks stay", () => {
    const draft = draftFromSpec(spec);
    expect(draft.database).toEqual({ family: "mysql", name: "nextcloud", env: "MYSQL_HOST=host" });
    expect(specFromDraft(draft).spec.database).toEqual(spec.database);
    const renamed = specFromDraft({ ...draft, database: { ...draft.database, name: "cloud" } });
    expect(renamed.spec.database).toEqual({
      name: "cloud",
      family: "mysql",
      env: { MYSQL_HOST: "host" },
    });
    expect(
      specFromDraft({ ...draft, database: { ...draft.database, family: "" } }).spec.database,
    ).toBeUndefined();
  });

  it("keeps a database of a kind the form doesn't offer", () => {
    const cache = { ...spec, database: { name: "cache", engine: "valkey" } } as AppSpec;
    const draft = draftFromSpec(cache);
    expect(draft.database.family).toBe("keyvalue");
    expect(specFromDraft(draft).spec.database).toEqual({
      name: "cache",
      engine: "valkey",
      family: "keyvalue",
    });
  });

  it("checks the name and what each variable holds", () => {
    const draft = {
      ...draftFromSpec(spec),
      database: { family: "postgresql", name: "9lives", env: "A=host\nB=socket\nnot a line" },
    };
    const problems = checkDraft(draft);
    expect(problems.database).toBe("name");
    expect(problems.databaseEnv).toEqual([2, 3]);
    expect(draftOK(problems)).toBe(false);
  });
});
