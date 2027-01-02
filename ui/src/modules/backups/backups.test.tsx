import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createIntl } from "react-intl";
import { describe, expect, it } from "vitest";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import { ApiError } from "@/lib/api/client";
import { shellMessages } from "@/lib/i18n";
import { fakeApi, fakeLive, json, renderShell } from "@/test/render";
import { changeSet } from "@/test/resources";
import {
  destinationProblems,
  draftProblem,
  draftSecrets,
  draftSpec,
  problemsAfter,
} from "./destination-fields";
import backups from "./index";
import catalogEntry from "./messages/en.json";
import catalogRest from "./messages/rest/en.json";
import { retentionText } from "./parts";
import { targetText } from "./policies";
import screenCatalog from "./screens/messages/en.json";

const catalog = { ...catalogEntry, ...catalogRest };

const messages = { ...shellMessages, ...catalog };

function kind(
  name: string,
  plural: string,
  title: string,
  titleField: string,
  scope = "server",
): Kind {
  return {
    name,
    module: name.split(".")[0],
    title,
    plural,
    description: `${title}s for tests.`,
    prefix: plural.slice(0, 4),
    scope,
    path: `/api/v1/${name.split(".")[0]}/${plural}`,
    risks: { create: "medium", update: "medium", delete: "high" },
    actions: [],
    indexes: [],
    events: [],
    backup: { covered: true },
    ui: { titleField },
    spec: { type: "object", properties: {} },
    status: { type: "object", properties: {} },
    inputs: {},
    outputs: {},
  } as unknown as Kind;
}

const kinds = [
  kind("backups.destination", "destinations", "Backup destination", "name"),
  kind("backups.policy", "policies", "Backup policy", "name"),
  kind("backups.restore", "restores", "Restore", "point", "account"),
  kind("backups.archive", "archives", "Account archive", "", "account"),
  kind("core.account", "accounts", "Account", "name"),
  kind("databases.database", "databases", "Database", "name", "account"),
];

function resource(
  id: string,
  kindName: string,
  spec: unknown,
  status: unknown,
  scope = { level: "server" },
): Resource {
  return {
    id,
    kind: kindName,
    scope,
    generation: 1,
    revision: 2,
    createdAt: "2026-10-20T10:00:00Z",
    updatedAt: "2026-10-26T10:00:00Z",
    spec,
    status,
  } as Resource;
}

const offsite = resource(
  "bkdest_1",
  "backups.destination",
  {
    name: "offsite",
    type: "sftp",
    sftp: {
      host: "backup.example.com",
      user: "racksail",
      path: "/backups",
      hostKey: "ssh-ed25519 AAAA",
    },
  },
  {
    phase: "ready",
    repository: "abcdef0123",
    location: "sftp:racksail@backup.example.com:/backups",
    sizeBytes: 5e9,
    lastBackup: "2026-10-26T02:10:00Z",
    check: { at: "2026-10-12T03:00:00Z", passed: true },
    test: {
      at: "2026-10-12T03:05:00Z",
      passed: false,
      message: "index.php differs from the backup",
    },
  },
);

const nightly = resource(
  "bkpol_1",
  "backups.policy",
  {
    name: "nightly",
    target: { allAccounts: true, server: true },
    frequency: "daily",
    keep: { daily: 7, weekly: 4 },
    destinations: ["bkdest_1"],
  },
  {
    phase: "ready",
    last: {
      run: "bkrun_1",
      started: "2026-10-26T02:00:00Z",
      outcome: "partial",
      message: "acme: wp-content/uploads/big.mp4: permission denied",
    },
    lastSuccess: "2026-10-25T02:00:00Z",
  },
);

const point = {
  id: "backup:bkdest_1:0123456789abcdef",
  source: "backup",
  time: "2026-10-26T02:05:00Z",
  scope: { level: "account", id: "acct_1" },
  reason: "Backup",
  origin: "bkpol_1",
  originName: "nightly",
  destination: "bkdest_1",
  destinationName: "offsite",
  resources: [
    {
      id: "site_1",
      kind: "web.site",
      title: "shop",
      paths: ["/srv/racksail/accounts/acme/sites/shop"],
    },
    {
      id: "db_1",
      kind: "databases.database",
      title: "shopdb",
      dumps: "/var/lib/racksail/backups/staging/acct1/dumps/db1",
    },
  ],
  manifest: true,
};

const overview = (extra: Record<string, unknown> = {}) => ({
  scope: { level: "server" },
  policies: [
    {
      policy: "bkpol_1",
      name: "nightly",
      frequency: "daily",
      keep: { daily: 7, weekly: 4 },
      next: "2026-10-27T02:00:00Z",
      last: { run: "bkrun_1", started: "2026-10-26T02:00:00Z", outcome: "partial" },
    },
  ],
  latest: [point],
  lastBackup: "2026-10-26T02:05:00Z",
  key: {
    exists: true,
    id: "bkkey_1",
    fingerprint: "7f3a-91c2",
    ageDays: 30,
    destinations: ["bkdest_1"],
  },
  ...extra,
});

type Route = (request: Request) => Response | Promise<Response>;

function api(extra: Record<string, Route> = {}) {
  return fakeApi({
    "GET /api/v1/kinds": () => json({ kinds }),
    "GET /api/v1/backups/destinations": () => json({ items: [offsite] }),
    "GET /api/v1/backups/policies": () => json({ items: [nightly] }),
    "GET /api/v1/backups/policies/bkpol_1": () => json(nightly),
    "GET /api/v1/backups/restores": () => json({ items: [] }),
    "GET /api/v1/backups/overview": () => json(overview()),
    "GET /api/v1/backups/points": () => json({ points: [point] }),
    "GET /api/v1/backups/runs": () => json({ runs: [] }),
    "GET /api/v1/backups/key": () => json({ exists: false }),
    "GET /api/v1/databases/databases": () => json({ items: [] }),
    ...extra,
  });
}

const intl = createIntl({ locale: "en", messages: { ...catalog, ...screenCatalog } });

describe("the backups module's words", () => {
  it("say what a retention keeps and what a policy takes", () => {
    expect(retentionText(intl, { daily: 7, weekly: 4, monthly: 6 })).toBe(
      "7 daily, 4 weekly, 6 monthly",
    );
    expect(retentionText(intl, {})).toBe("the newest");
    expect(retentionText(intl, { last: 3 })).toBe("the newest 3");
    expect(targetText(intl, { server: true, allAccounts: true })).toBe(
      "the server itself and every account",
    );
    expect(targetText(intl, { accounts: ["a", "b"], paths: ["/mnt/racksail/tank"] })).toBe(
      "2 accounts and 1 folder",
    );
    expect(targetText(intl, { server: true, plans: ["hplan_1", "hplan_2"] })).toBe(
      "the server itself and the accounts on 2 plans",
    );
    expect(targetText(intl, {})).toBe("nothing");
  });

  it("turn what a destination's form holds into its settings, keeping its secret apart", () => {
    const sftp = {
      type: "sftp" as const,
      fields: {
        host: " backup.example.com ",
        user: "racksail",
        path: "/backups",
        hostKey: "ssh-ed25519 AAAA",
        port: "2222",
      },
      secrets: { "sftp.privateKey": "-----BEGIN OPENSSH PRIVATE KEY-----" },
    };
    expect(draftSpec("offsite", sftp)).toEqual({
      name: "offsite",
      type: "sftp",
      sftp: {
        host: "backup.example.com",
        user: "racksail",
        path: "/backups",
        hostKey: "ssh-ed25519 AAAA",
        port: 2222,
      },
    });
    expect(draftSecrets(sftp)).toEqual({
      "sftp.privateKey": "-----BEGIN OPENSSH PRIVATE KEY-----",
    });
    const local = {
      type: "local" as const,
      fields: { pool: "pool_1", quotaGiB: "2" },
      secrets: {},
    };
    expect(draftSpec("usb", local)).toEqual({
      name: "usb",
      type: "local",
      local: { pool: "pool_1", quotaBytes: 2 * 1024 ** 3 },
    });
    expect(draftSecrets(local)).toEqual({});
    expect(
      draftSpec("s3", {
        type: "s3",
        fields: { endpoint: "s3.amazonaws.com", bucket: "b", accessKeyId: "AK" },
        secrets: {},
      }),
    ).toEqual({
      name: "s3",
      type: "s3",
      s3: { endpoint: "s3.amazonaws.com", bucket: "b", accessKeyId: "AK" },
    });
    const vault = {
      type: "provider" as const,
      fields: { provider: "vault", settings: '{"folder": "web1"}' },
      secrets: { "provider.secret": "open sesame" },
    };
    expect(draftSpec("vault", vault)).toEqual({
      name: "vault",
      type: "provider",
      provider: { name: "vault", settings: { folder: "web1" } },
    });
    expect(draftSecrets(vault)).toEqual({ "provider.secret": "open sesame" });
    expect(draftProblem(vault)).toBeNull();
    expect(draftProblem({ ...vault, fields: { provider: "vault", settings: "[1]" } })).toBe(
      "backups.dest.badSettings",
    );
    expect(draftProblem({ ...vault, fields: {} })).toBe("backups.dest.chooseProvider");
  });

  it("place what the panel finds wrong by field, and let a field's problem go once it changes", () => {
    const words = createIntl({ locale: "en", messages: shellMessages });
    const bad = (location: string, reason: string) => ({
      code: "core.bad_value",
      location,
      message: `This value isn't valid: ${reason}.`,
      params: { reason },
    });
    const error = new ApiError(422, {
      type: "about:blank",
      status: 422,
      code: "core.invalid",
      errors: [
        bad("body.spec.name", "use lowercase letters"),
        bad("body.spec.s3.endpoint", "use the storage's host name"),
        bad("body.secrets.s3.secretAccessKey", "give the secret"),
        { code: "core.forbidden", location: "body.scope", message: "Not here." },
      ],
    });
    const problems = destinationProblems(words, error);
    expect(problems).toEqual({
      name: "This value isn't valid: use lowercase letters.",
      "s3.endpoint": "This value isn't valid: use the storage's host name.",
      "s3.secretAccessKey": "This value isn't valid: give the secret.",
    });
    expect(destinationProblems(words, new Error("offline"))).toEqual({});
    const s3 = {
      type: "s3" as const,
      fields: { endpoint: "s3", bucket: "b" },
      secrets: { "s3.secretAccessKey": "x" },
    };
    expect(
      problemsAfter(problems, s3, { ...s3, fields: { ...s3.fields, endpoint: "s3.x" } }),
    ).toEqual({
      name: problems.name,
      "s3.secretAccessKey": problems["s3.secretAccessKey"],
    });
    expect(problemsAfter(problems, s3, { ...s3, secrets: { "s3.secretAccessKey": "y" } })).toEqual({
      name: problems.name,
      "s3.endpoint": problems["s3.endpoint"],
    });
    // Another type asks for other fields, so the old type's problems go.
    expect(problemsAfter(problems, s3, { type: "sftp", fields: {}, secrets: {} })).toEqual({
      name: problems.name,
    });
    const local = { type: "local" as const, fields: { path: "/srv" }, secrets: {} };
    expect(
      problemsAfter({ "local.path": "Wrong." }, local, { ...local, fields: { pool: "pool_1" } }),
    ).toEqual({});
  });
});

describe("the backups screens", () => {
  it("put what needs attention first on the overview", async () => {
    renderShell({ modules: [backups], messages, path: "/backups", api: api() });
    expect(
      await screen.findByText("The last backup of nightly worked only in part"),
    ).toBeInTheDocument();
    expect(
      screen.getByText("The restore test of offsite found something wrong"),
    ).toBeInTheDocument();
    expect(screen.getByText("index.php differs from the backup")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Browse" })).toHaveAttribute(
      "href",
      `/backups/restore?point=${encodeURIComponent(point.id)}`,
    );
  });

  it("walk through setting backups up, one step at a time", async () => {
    renderShell({
      modules: [backups],
      messages,
      path: "/backups",
      api: api({
        "GET /api/v1/backups/overview": () =>
          json(overview({ policies: [], latest: [], key: { exists: false } })),
        "GET /api/v1/backups/destinations": () => json({ items: [] }),
        "GET /api/v1/backups/policies": () => json({ items: [] }),
      }),
    });
    expect(await screen.findByText("Set up backups")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Make the backup key" })).toHaveAttribute(
      "href",
      "/backups/key",
    );
    // Each step needs the one before, so only the first is offered.
    expect(screen.queryByRole("link", { name: "Add a destination" })).toBeNull();
    // Nothing is said of how the backups do before there are any.
    expect(screen.queryByText("Needs attention")).toBeNull();
  });

  it("praise backups only once some were made", async () => {
    const status = nightly.status as { last: object };
    const quiet = (last: boolean) =>
      api({
        "GET /api/v1/backups/destinations": () => json({ items: [] }),
        "GET /api/v1/backups/policies": () =>
          json({
            items: [
              {
                ...nightly,
                status: {
                  ...status,
                  last: last ? { ...status.last, outcome: "succeeded" } : undefined,
                },
              },
            ],
          }),
      });
    const { unmount } = renderShell({
      modules: [backups],
      messages,
      path: "/backups",
      api: quiet(false),
    });
    expect(await screen.findByText("No backup has been made yet")).toBeInTheDocument();
    expect(screen.queryByText("Everything is backed up as it should be")).toBeNull();
    unmount();
    renderShell({ modules: [backups], messages, path: "/backups", api: quiet(true) });
    expect(await screen.findByText("Everything is backed up as it should be")).toBeInTheDocument();
  });

  it("restore a file and a database from a moment in the time browser", async () => {
    let body: unknown;
    let url = "";
    const user = userEvent.setup();
    renderShell({
      modules: [backups],
      messages,
      path: "/backups/restore",
      api: api({
        [`GET /api/v1/backups/points/${encodeURIComponent(point.id)}/files`]: (request) => {
          const dir = new URL(request.url).searchParams.get("dir");
          return json(
            dir
              ? {
                  dir,
                  entries: [
                    {
                      name: "wp-config.php",
                      type: "file",
                      path: `${dir}/wp-config.php`,
                      size: 2048,
                    },
                    { name: "wp-content", type: "dir", path: `${dir}/wp-content` },
                  ],
                }
              : {
                  entries: [
                    { name: "shop", type: "dir", path: "/srv/racksail/accounts/acme/sites/shop" },
                  ],
                },
          );
        },
        "POST /api/v1/backups/restores": async (request) => {
          url = request.url;
          body = await request.json();
          return json(changeSet({ id: "chg_restore", title: "Restore 2 things", risk: "high" }));
        },
      }),
    });
    await user.click(await screen.findByRole("button", { name: "shop" }));
    await user.click(await screen.findByRole("checkbox", { name: "Choose wp-config.php" }));
    await user.click(screen.getByRole("checkbox", { name: "Choose shopdb" }));
    await user.click(screen.getByRole("button", { name: "Restore 2 things" }));
    await waitFor(() =>
      expect(body).toEqual({
        spec: {
          point: point.id,
          paths: ["/srv/racksail/accounts/acme/sites/shop/wp-config.php"],
          resources: [{ id: "db_1" }],
        },
        scope: { level: "account", id: "acct_1" },
      }),
    );
    expect(new URL(url).searchParams.get("dryRun")).toBe("true");
    expect(await screen.findByRole("dialog")).toHaveTextContent("Restore 2 things");
  });

  it("say what of a restore its restore point holds nothing of", async () => {
    const done = (id: string, status: Record<string, unknown>) =>
      resource(
        id,
        "backups.restore",
        { point: point.id, paths: ["/srv/racksail/media"] },
        { phase: "ready", started: "2026-10-26T12:00:00Z", files: 1, bytes: 9, ...status },
      );
    const media = (name: string) => `/srv/racksail/media/${name}`;
    renderShell({
      modules: [backups],
      messages,
      path: "/backups/restores",
      api: api({
        "GET /api/v1/backups/restores": () =>
          json({
            items: [
              done("bkrst_1", { state: "done", lacking: [media("disk")] }),
              done("bkrst_2", { state: "done", lacking: ["a", "b", "c", "d", "e"].map(media) }),
              done("bkrst_3", { state: "done" }),
              done("bkrst_4", {
                state: "failed",
                error: "It holds no files in there.",
                lacking: [media("new")],
              }),
              done("bkrst_5", {
                state: "done",
                lacking: [media("disk")],
                kept: ["/mnt/racksail/tank/films"],
              }),
            ],
          }),
      }),
    });
    const table = await screen.findByRole("table", { name: "Restores" });
    const states = within(table)
      .getAllByRole("row")
      .slice(1)
      .map((row) => within(row).getAllByRole("cell")[2]?.textContent);
    expect(states).toEqual([
      "DoneThe restore point holds nothing of /srv/racksail/media/disk.",
      "DoneThe restore point holds nothing of /srv/racksail/media/a, /srv/racksail/media/b, /srv/racksail/media/c and 2 more paths.",
      "Done",
      "FailedIt holds no files in there.",
      "DoneThe restore point holds nothing of /srv/racksail/media/disk.Still on the server's pools, so it stayed as it was: /mnt/racksail/tank/films.",
    ]);
  });

  it("put back what a restore replaced, from the snapshot taken just before it", async () => {
    const before = "request:bkreq_1";
    const paths = ["/srv/racksail/media/photos", "/srv/racksail/media/list.txt"];
    let body: unknown;
    const user = userEvent.setup();
    renderShell({
      modules: [backups],
      messages,
      path: "/backups/restores",
      api: api({
        "GET /api/v1/backups/restores": () =>
          json({
            items: [
              resource(
                "bkrst_1",
                "backups.restore",
                { point: point.id, paths, replace: true },
                { phase: "ready", state: "done", files: 2, bytes: 9, snapshot: before },
              ),
            ],
          }),
        [`GET /api/v1/backups/points/${encodeURIComponent(before)}`]: () =>
          json({
            id: before,
            source: "request",
            time: "2026-10-26T12:00:00Z",
            scope: { level: "server" },
            reason: "Before restoring from Backup",
            paths,
          }),
        "POST /api/v1/backups/restores": async (request) => {
          body = await request.json();
          return json(changeSet({ id: "chg_back", title: "Put it back", risk: "high" }));
        },
      }),
    });
    await user.click(await screen.findByRole("button", { name: "Put back" }));
    expect(await screen.findByRole("dialog")).toHaveTextContent("Put it back");
    expect(body).toEqual({
      spec: {
        point: before,
        paths,
        replace: true,
        description: "Putting back what a restore replaced",
      },
      scope: { level: "server" },
    });
  });

  it("try a restore that failed again, or forget it", async () => {
    const asked: string[] = [];
    const user = userEvent.setup();
    const restore = (id: string, status: object) =>
      resource(
        id,
        "backups.restore",
        { point: point.id, paths: ["/srv/racksail/media"] },
        { phase: "ready", ...status },
      );
    renderShell({
      modules: [backups],
      messages,
      path: "/backups/restores",
      api: api({
        "GET /api/v1/backups/restores": () =>
          json({
            items: [
              restore("bkrst_1", { state: "failed", files: 3, bytes: 9, error: "One isn't back." }),
              restore("bkrst_2", { state: "done", files: 1, bytes: 9 }),
              restore("bkrst_3", { state: "running" }),
            ],
          }),
        "POST /api/v1/backups/restores/bkrst_1/actions/retry": (request) => {
          asked.push(`retry ${new URL(request.url).searchParams.get("dryRun")}`);
          return json(changeSet({ id: "chg_again", title: "Once more", risk: "high" }));
        },
        "DELETE /api/v1/backups/restores/bkrst_1": (request) => {
          asked.push(`delete ${new URL(request.url).searchParams.get("dryRun")}`);
          return json(changeSet({ id: "chg_gone", title: "No more", risk: "low" }));
        },
      }),
    });
    expect(await screen.findByText("3 files, 9 B")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Try again" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("What came back already stays as it is now.");
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("button", { name: "Delete" }));
    expect(await screen.findByRole("dialog")).toHaveTextContent("isn't tried again");
    await waitFor(() => expect(asked).toEqual(["retry true", "delete true"]));
  });

  it("name a database's dump in the time browser by the database, not its ID", async () => {
    const user = userEvent.setup();
    const dumps = "/var/lib/racksail/backups/staging/acct1/dumps/db1";
    renderShell({
      modules: [backups],
      messages,
      path: "/backups/restore",
      api: api({
        [`GET /api/v1/backups/points/${encodeURIComponent(point.id)}/files`]: (request) => {
          const dir = new URL(request.url).searchParams.get("dir");
          return json(
            dir
              ? {
                  dir,
                  entries: [
                    { name: "shopdb.sql", type: "file", path: `${dir}/shopdb.sql`, size: 54 },
                  ],
                }
              : {
                  entries: [
                    { name: "shop", type: "dir", path: "/srv/racksail/accounts/acme/sites/shop" },
                    { name: "db1", type: "dir", path: dumps },
                  ],
                },
          );
        },
      }),
    });
    expect(
      await screen.findByRole("checkbox", { name: "Choose The dump of shopdb" }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "db1" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "The dump of shopdb" }));
    expect(await screen.findByText("shopdb.sql")).toBeInTheDocument();
    expect(screen.getByText("54 B")).toBeInTheDocument();
    // The breadcrumb starts at the dump, under the same name.
    const where = screen.getByRole("navigation", { name: "Where you are in the restore point" });
    expect(within(where).getByText("The dump of shopdb")).toHaveAttribute("aria-current", "page");
    expect(within(where).queryByText(/db1/)).toBeNull();
  });

  it("say what a backup that isn't complete goes without", async () => {
    const incomplete = {
      ...point,
      lacks: [
        { resource: "db_2", what: "Database forum" },
        { what: "the settings of its resources" },
      ],
    };
    const complete = { ...point, id: "backup:bkdest_1:fedcba9876543210" };
    renderShell({
      modules: [backups],
      messages,
      path: "/backups/restore",
      api: api({
        "GET /api/v1/backups/points": () => json({ points: [incomplete, complete] }),
        [`GET /api/v1/backups/points/${encodeURIComponent(point.id)}/files`]: () =>
          json({ entries: [] }),
        [`GET /api/v1/backups/points/${encodeURIComponent(complete.id)}/files`]: () =>
          json({ entries: [] }),
      }),
    });
    const user = userEvent.setup();
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("This backup isn't complete");
    expect(within(alert).getByText("Database forum")).toBeInTheDocument();
    expect(within(alert).getByText("the settings of its resources")).toBeInTheDocument();
    const points = within(screen.getByRole("list", { name: "Restore points" }));
    const [first, second] = points.getAllByRole("button");
    expect(first).toHaveTextContent("Incomplete");
    expect(second).not.toHaveTextContent("Incomplete");
    await user.click(second as HTMLElement);
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  });

  it("show the backup key once and keep it only once it's typed back", async () => {
    let confirmed: unknown;
    let url = "";
    const user = userEvent.setup();
    renderShell({
      modules: [backups],
      messages,
      path: "/backups/key",
      api: api({
        "POST /api/v1/backups/key/ceremony": () =>
          json({
            ceremony: "bkcer_1",
            key: "7G2K-QW9D-AAAA-BBBB-CCCC-DDDD-EEEE-FFFF-GGGG",
            fingerprint: "1234-abcd",
            expires: "2026-10-26T12:30:00Z",
          }),
        "POST /api/v1/backups/key/ceremony/bkcer_1/confirm": async (request) => {
          url = request.url;
          confirmed = await request.json();
          return json(
            changeSet({ id: "chg_key", title: "Keep the backup key 1234-abcd", risk: "high" }),
          );
        },
      }),
    });
    await user.click(await screen.findByRole("button", { name: "Make the backup key" }));
    expect(await screen.findByText("Your new backup key")).toBeInTheDocument();
    expect(screen.getByText("7G2K")).toBeInTheDocument();
    const next = screen.getByRole("button", { name: "I've saved it" });
    expect(next).toBeDisabled();
    await user.click(
      screen.getByRole("checkbox", {
        name: "I saved the key somewhere safe, away from this server",
      }),
    );
    await user.click(next);
    // The key isn't on screen any more while it's typed back.
    expect(screen.queryByText("7G2K")).toBeNull();
    await user.type(
      screen.getByRole("textbox", { name: "Backup key" }),
      "7g2k qw9d aaaa bbbb cccc dddd eeee ffff gggg",
    );
    await user.click(screen.getByRole("button", { name: "Keep this key" }));
    await waitFor(() =>
      expect(confirmed).toEqual({ key: "7g2k qw9d aaaa bbbb cccc dddd eeee ffff gggg" }),
    );
    expect(new URL(url).searchParams.get("dryRun")).toBe("true");
  });

  it("name the key each destination still moving opens with", async () => {
    const usb = resource(
      "bkdest_2",
      "backups.destination",
      { name: "usb", type: "local" },
      { phase: "failed", location: "/srv/racksail/backups/usb" },
    );
    renderShell({
      modules: [backups],
      messages,
      path: "/backups/key",
      api: api({
        "GET /api/v1/backups/destinations": () => json({ items: [offsite, usb] }),
        // usb was away through two ceremonies, so it opens with the key
        // before the one offsite still opens with.
        "GET /api/v1/backups/key": () =>
          json({
            exists: true,
            fingerprint: "1234-abcd",
            replacing: true,
            pending: ["bkdest_1", "bkdest_2", "bkdest_3"],
            pendingKeys: { bkdest_1: "7f3a-91c2", bkdest_2: "0c4e-5d11" },
          }),
      }),
    });
    expect(await screen.findByText("Destinations are moving to the new key")).toBeInTheDocument();
    expect(
      screen.getByText(
        "Still opening with a key this one replaced: offsite (key 7f3a-91c2), usb (key 0c4e-5d11), and bkdest_3. Keep your saved copy of each of those keys until they have moved.",
      ),
    ).toBeInTheDocument();
  });

  it("add an SFTP destination with the host key read and its private key kept apart", async () => {
    let body: unknown;
    const user = userEvent.setup();
    renderShell({
      modules: [backups],
      messages,
      path: "/backups/destinations/new",
      api: api({
        "GET /api/v1/backups/key": () => json({ exists: true, fingerprint: "7f3a-91c2" }),
        "GET /api/v1/backups/hostkeys": () =>
          json({
            keys: [
              { key: "ssh-ed25519 AAAAC3Nza", type: "ssh-ed25519", fingerprint: "SHA256:abc" },
            ],
          }),
        "POST /api/v1/backups/destinations": async (request) => {
          body = await request.json();
          return json(
            changeSet({ id: "chg_dest", title: "Add the destination offsite", risk: "medium" }),
          );
        },
      }),
    });
    await user.type(await screen.findByRole("textbox", { name: "Name" }), "offsite");
    await user.click(screen.getByRole("radio", { name: /SFTP server/ }));
    await user.type(screen.getByRole("textbox", { name: "Server" }), "backup.example.com");
    await user.type(screen.getByRole("textbox", { name: "User" }), "racksail");
    await user.type(screen.getByRole("textbox", { name: "Folder on the server" }), "/backups/web1");
    await user.click(screen.getByRole("button", { name: "Read the server's keys" }));
    await user.click(await screen.findByRole("radio", { name: /SHA256:abc/ }));
    await user.type(
      screen.getByRole("textbox", { name: "Private key" }),
      "-----BEGIN OPENSSH PRIVATE KEY-----",
    );
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(body).toEqual({
        spec: {
          name: "offsite",
          type: "sftp",
          sftp: {
            host: "backup.example.com",
            user: "racksail",
            path: "/backups/web1",
            hostKey: "ssh-ed25519 AAAAC3Nza",
          },
        },
        scope: { level: "server" },
        secrets: { "sftp.privateKey": "-----BEGIN OPENSSH PRIVATE KEY-----" },
      }),
    );
  });

  it("add an add-on's destination, its settings as JSON and its secret kept apart", async () => {
    let body: unknown;
    const user = userEvent.setup();
    renderShell({
      modules: [backups],
      messages,
      path: "/backups/destinations/new",
      api: api({
        "GET /api/v1/backups/key": () => json({ exists: true, fingerprint: "7f3a-91c2" }),
        "GET /api/v1/backups/providers": () =>
          json({
            providers: [
              {
                name: "vault",
                title: "Vault",
                description: "Keeps backups in the vault.",
                owner: "addon:vault",
                schema: { type: "object" },
              },
            ],
          }),
        "POST /api/v1/backups/destinations": async (request) => {
          body = await request.json();
          return json(
            changeSet({ id: "chg_dest", title: "Add the destination vault", risk: "medium" }),
          );
        },
      }),
    });
    await user.click(await screen.findByRole("radio", { name: /An add-on's/ }));
    // Sent with nothing filled in, it says what needs attention instead.
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(screen.getByText("2 fields need attention.")).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: "Name" })).toHaveFocus();
    expect(screen.getAllByText("Choose a provider").length).toBeGreaterThan(1);
    expect(body).toBeUndefined();
    await user.type(screen.getByRole("textbox", { name: "Name" }), "vault");
    await user.click(screen.getByRole("combobox", { name: "Provider" }));
    await user.click(await screen.findByRole("option", { name: "Vault" }));
    expect(screen.getByText("Keeps backups in the vault.")).toBeInTheDocument();
    const settings = screen.getByRole("textbox", { name: "Settings" });
    await user.type(settings, "[[1]");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(screen.getByText("One field needs attention.")).toBeInTheDocument();
    expect(settings).toHaveFocus();
    expect(body).toBeUndefined();
    await user.clear(settings);
    await user.type(settings, '{{"folder": "web1"}');
    await user.type(screen.getByLabelText("Secret"), "open sesame");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(body).toEqual({
        spec: {
          name: "vault",
          type: "provider",
          provider: { name: "vault", settings: { folder: "web1" } },
        },
        scope: { level: "server" },
        secrets: { "provider.secret": "open sesame" },
      }),
    );
  });

  it("send the accounts on a hosting plan to a destination of their own", async () => {
    let body: { spec?: { target?: unknown; destinations?: unknown } } = {};
    const user = userEvent.setup();
    const plan = (id: string, name: string) =>
      resource(id, "hosting.plan", { name }, { phase: "ready" });
    renderShell({
      modules: [backups],
      messages,
      path: "/backups/policies/new",
      api: api({
        "GET /api/v1/kinds": () =>
          json({ kinds: [...kinds, kind("hosting.plan", "plans", "Hosting plan", "name")] }),
        "GET /api/v1/hosting/plans": () =>
          json({ items: [plan("hplan_1", "Pro"), plan("hplan_2", "Basic")] }),
        "POST /api/v1/backups/policies": async (request) => {
          body = await request.json();
          return json(changeSet({ id: "chg_pro", title: "Add the policy pro", risk: "medium" }));
        },
      }),
    });
    await user.type(await screen.findByRole("textbox", { name: "Name" }), "pro");
    await user.click(
      screen.getByRole("radio", {
        name: "The accounts on some hosting plans, those opened on or moved to them later too",
      }),
    );
    await user.click(await screen.findByRole("checkbox", { name: "Pro" }));
    await user.click(await screen.findByRole("checkbox", { name: /offsite/ }));
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(body.spec?.target).toEqual({ plans: ["hplan_1"] }));
    expect(body.spec?.destinations).toEqual(["bkdest_1"]);
  });

  it("offer the accounts on plans only while there are hosting plans", async () => {
    renderShell({ modules: [backups], messages, path: "/backups/policies/new", api: api() });
    expect(await screen.findByRole("radio", { name: "Some accounts" })).toBeInTheDocument();
    expect(screen.queryByRole("radio", { name: /hosting plans/ })).toBeNull();
  });

  it("back a policy up now through its preview", async () => {
    let url = "";
    const user = userEvent.setup();
    renderShell({
      modules: [backups],
      messages,
      path: "/backups/policies/bkpol_1",
      api: api({
        "POST /api/v1/backups/policies/bkpol_1/actions/run": (request) => {
          url = request.url;
          return json(changeSet({ id: "chg_run", title: "Back up nightly now", risk: "low" }));
        },
      }),
    });
    expect(await screen.findByRole("heading", { name: "nightly" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Back up now" }));
    await waitFor(() => expect(new URL(url).searchParams.get("dryRun")).toBe("true"));
    expect(await screen.findByRole("dialog")).toHaveTextContent("Back up nightly now");
  });

  it("show a backup that ran as its policy says it started and ended", async () => {
    const { live, sources } = fakeLive();
    const run = {
      id: "bkrun_2",
      policy: "bkpol_1",
      frequency: "daily",
      manual: true,
      started: "2026-10-27T09:00:00Z",
      outcome: "running",
      destinations: [{ destination: "bkdest_1", name: "offsite", outcome: "running" }],
    };
    let runs: unknown[] = [];
    renderShell({
      modules: [backups],
      messages,
      live,
      path: "/backups/policies/bkpol_1",
      api: api({ "GET /api/v1/backups/runs": () => json({ runs }) }),
    });
    expect(await screen.findByText("No backups yet")).toBeInTheDocument();
    const stream = sources.find((source) => source.url.startsWith("/api/v1/resources/stream"));
    act(() => stream?.open());

    runs = [run];
    act(() => stream?.emit("notice", { op: "status", id: "bkpol_1", kind: "backups.policy" }));
    const table = await screen.findByRole("table", { name: "Backups that ran" });
    // The newest backup is the first row after the header.
    const newest = () => within(table).getAllByRole("row")[1] as HTMLElement;
    const row = newest();
    expect(row).toHaveTextContent("started by hand");
    expect(within(row).getAllByRole("cell")[1]).toHaveTextContent(/^Running/);

    // Another policy's notice says nothing about this one's backups.
    runs = [{ ...run, outcome: "succeeded", finished: "2026-10-27T09:01:00Z" }];
    act(() => stream?.emit("notice", { op: "status", id: "bkpol_2", kind: "backups.policy" }));
    act(() => stream?.emit("notice", { op: "status", id: "bkpol_1", kind: "backups.destination" }));
    await new Promise((resolve) => setTimeout(resolve, 400));
    expect(within(row).getAllByRole("cell")[1]).toHaveTextContent(/^Running/);

    act(() => stream?.emit("notice", { op: "status", id: "bkpol_1", kind: "backups.policy" }));
    await waitFor(() =>
      expect(within(newest()).getAllByRole("cell")[1]).toHaveTextContent(/^Worked/),
    );
  });
});
