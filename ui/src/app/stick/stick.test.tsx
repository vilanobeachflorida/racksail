import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { stepIds } from "@/app/onboarding/api";
import type { PanelSession } from "@/lib/api/session";
import type { Job } from "@/lib/changes";
import { shellMessages } from "@/lib/i18n";
import { axeTimeout, axeViolations } from "@/test/axe";
import { fakeApi, fakeLive, json, renderShell } from "@/test/render";
import { changeSet } from "@/test/resources";
import { page } from "../identity/page";
import type { PoolChoice, SpareChoice, Stick, StickStatus } from "./api";

const id = "usbstick_01jq0000000000000000000001";

function stick(status: Partial<StickStatus> = {}): Stick {
  return {
    id,
    kind: "core.usb_stick",
    scope: { level: "server" },
    generation: 1,
    revision: 1,
    createdAt: "2026-12-15T10:00:00Z",
    updatedAt: "2026-12-15T10:00:00Z",
    spec: {},
    status: { phase: "ready", data: "memory", image: "1.2.3+20261215", present: true, ...status },
  } as Stick;
}

/** The stick of a server whose data is on the pool tank. */
const kept = (status: Partial<StickStatus> = {}) =>
  stick({ data: "pool", pool: "tank", poolId: "pool_01", admin: "ada", ...status });

const tank: PoolChoice = {
  id: "pool_01",
  name: "tank",
  type: "btrfs",
  sizeBytes: 500e9,
  freeBytes: 400e9,
  usable: true,
};

/** A pool that has the data of a server that ran from a stick before. */
const old: PoolChoice = {
  ...tank,
  id: "pool_02",
  name: "old",
  usable: false,
  problem: { code: "stick.other_server", message: "taken", params: { pool: "old" } },
  server: { name: "nas1", racksail: "1.2.2", lastUsed: "2026-12-01T09:00:00Z" },
} as PoolChoice;

function session(usbStick: "memory" | "pool" | undefined): PanelSession {
  return {
    user: { id: "usr_01", name: "Ada", email: "ada@example.com" },
    permissions: ["*"],
    ...(usbStick ? { usbStick } : {}),
  } as unknown as PanelSession;
}

/** The wizard of a server, with the first step only a stick's server has. */
const wizard = (data?: "todo" | "done" | "skipped") => ({
  finished: false,
  steps: [
    ...(data ? [{ id: "data", state: data }] : []),
    ...stepIds.map((step) => ({ id: step, state: "todo" })),
  ],
  server: { hostname: "nas1", fqdn: "nas1.example.com", memoryBytes: 8 * 2 ** 30, arch: "amd64" },
});

type Routes = NonNullable<Parameters<typeof fakeApi>[0]>;

const problem = (status: number, code: string, params: Record<string, unknown> = {}) =>
  new Response(JSON.stringify({ type: "about:blank", status, code, params }), {
    status,
    headers: { "Content-Type": "application/problem+json" },
  });

function open(
  path: string,
  routes: Routes,
  {
    now = stick(),
    states = { storage: "on", backups: "on" },
    can,
    live,
  }: {
    now?: Stick;
    states?: Parameters<typeof renderShell>[0]["states"];
    can?: (permission: string) => boolean;
    live?: Parameters<typeof renderShell>[0]["live"];
  } = {},
) {
  return renderShell({
    modules: [],
    messages: shellMessages,
    api: fakeApi({
      "GET /api/v1/jobs": () => json({ jobs: [] }),
      "GET /api/v1/events": () => json({ events: [] }),
      "GET /api/v1/kinds": () => json({ kinds: [] }),
      "GET /api/v1/setup": () => json(wizard("todo")),
      "GET /api/v1/core/usb-stick": () => json({ items: [now] }),
      "GET /api/v1/core/usb-stick/pools": () => json({ pools: [tank, old] }),
      "GET /api/v1/core/usb-stick/copies": () => json({ copies: [] }),
      "GET /api/v1/core/usb-stick/spares": () => json({ sticks: [] }),
      [`POST /api/v1/changesets/${changeSet().id}/apply`]: () => {
        applied++;
        return json({ ...changeSet(), state: "applying", dryRun: false, job: "job_01" });
      },
      ...routes,
    }),
    path,
    states,
    ...(can ? { can } : {}),
    ...(live ? { live } : {}),
    session: session(now.status?.data === "pool" ? "pool" : "memory"),
  });
}

/** Answers an action's preview, and keeps what each asked. */
function action(sent: unknown[], title: string) {
  return async (request: Request) => {
    expect(new URL(request.url).searchParams.get("dryRun")).toBe("true");
    const text = await request.text();
    sent.push(text === "" ? undefined : JSON.parse(text));
    return json(changeSet({ title, changes: [] }));
  };
}

/** Applies the change that is previewed, which asks for the name of what it erases. */
async function agree(user: ReturnType<typeof userEvent.setup>, name: string) {
  const dialog = await screen.findByRole("dialog");
  await user.click(within(dialog).getByRole("button", { name: "Apply" }));
  const sure = await screen.findByRole("alertdialog");
  const yes = within(sure).getByRole("button", { name: "Make a spare" });
  expect(yes).toBeDisabled();
  await user.type(within(sure).getByRole("textbox"), name);
  await user.click(yes);
}

let loaded: string[] = [];
let applied = 0;

beforeEach(() => {
  loaded = [];
  applied = 0;
  vi.spyOn(page, "load").mockImplementation((path) => {
    loaded.push(path);
  });
});

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("where the data of a server on a USB stick goes", () => {
  it("comes first in the setup wizard, with the login, and waits for the server", {
    timeout: axeTimeout(1) + 20_000,
  }, async () => {
    const user = userEvent.setup();
    const sent: unknown[] = [];
    const logins: unknown[] = [];
    let away = false;
    const { container } = open("/welcome", {
      "PUT /api/v1/core/usb-stick/login": async (request) => {
        logins.push(await request.json());
        return new Response(null, { status: 204 });
      },
      [`POST /api/v1/core/usb-stick/${id}/actions/use_pool`]: action(sent, "Move the data"),
      "GET /api/v1/jobs/job_01": () => {
        // The panel goes away for the restart, and is back after it.
        away = !away;
        return away ? problem(502, "core.unavailable") : json({ id: "job_01", state: "succeeded" });
      },
    });
    const steps = await screen.findByRole("navigation", { name: "Setup steps" });
    const names = within(steps).getAllByRole("button");
    expect(names).toHaveLength(stepIds.length + 1);
    expect(names[0]).toHaveTextContent("Data");
    expect(names[0]).toHaveAttribute("aria-current", "step");
    const pool = await screen.findByRole("radio", { name: /^tank/ });
    expect(pool).toBeEnabled();
    // Nothing to move yet, and no login to ask for, until there is a pool.
    expect(screen.queryByRole("button", { name: /^Move the data/ })).toBeNull();
    expect(screen.queryByLabelText("Login name")).toBeNull();
    await user.click(pool);
    expect(await axeViolations(container)).toEqual([]);

    // A login in part says what is missing, and nothing is sent.
    await user.type(screen.getByRole("textbox", { name: "Login name" }), "ada");
    await user.click(screen.getByRole("button", { name: "Move the data to tank" }));
    expect(screen.getByLabelText("Password")).toHaveAccessibleDescription(
      /Give a password or an SSH key\./,
    );
    expect(logins).toEqual([]);
    await user.type(
      screen.getByRole("textbox", { name: "SSH public keys" }),
      "ssh-ed25519 AAAA ada@laptop\n\nssh-ed25519 BBBB ada@desk\n",
    );
    await user.click(screen.getByRole("button", { name: "Move the data to tank" }));
    const dialog = await screen.findByRole("dialog");
    expect(logins).toEqual([
      { username: "ada", sshKeys: ["ssh-ed25519 AAAA ada@laptop", "ssh-ed25519 BBBB ada@desk"] },
    ]);
    expect(sent).toEqual([{ pool: "pool_01" }]);
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    const waiting = await screen.findByRole("heading", {
      name: "The server moves its data and restarts",
    });
    await waitFor(() => expect(waiting).toHaveFocus());
    await waitFor(() => expect(loaded).toEqual(["/welcome"]), { timeout: 8000 });
  });

  it("sets the data of another server aside only when told to", async () => {
    const user = userEvent.setup();
    const sent: unknown[] = [];
    open("/settings/usb-stick", {
      [`POST /api/v1/core/usb-stick/${id}/actions/use_pool`]: action(sent, "Move the data"),
    });
    await user.click(await screen.findByRole("radio", { name: /^old/ }));
    const move = screen.getByRole("button", { name: "Move the data to old" });
    expect(move).toBeDisabled();
    await user.click(
      screen.getByRole("checkbox", { name: "Set the data of nas1 aside and go on as this server" }),
    );
    await user.click(move);
    await screen.findByRole("dialog");
    expect(sent).toEqual([{ pool: "pool_02", instead: true }]);
  });

  it("warns of hard disks, and says why a pool won't do", async () => {
    const user = userEvent.setup();
    open("/settings/usb-stick", {
      "GET /api/v1/core/usb-stick/pools": () =>
        json({
          pools: [
            { ...tank, rotational: true, readOnly: true },
            {
              ...tank,
              id: "pool_03",
              name: "small",
              usable: false,
              problem: { code: "stick.type", message: "Its data would be gone with one disk." },
            },
          ],
        }),
    });
    const small = await screen.findByRole("radio", { name: /^small/ });
    expect(small).toBeDisabled();
    expect(screen.getByText("Its data would be gone with one disk.")).toBeInTheDocument();
    await user.click(screen.getByRole("radio", { name: /^tank/ }));
    expect(screen.getByText("The hard disks of tank won't sleep any more")).toBeInTheDocument();
    expect(screen.getByText("tank is read-only so far")).toBeInTheDocument();
  });

  it("offers the ways to a pool when there is none, and the storage module when it's off", async () => {
    const turned: unknown[] = [];
    const none = open("/settings/usb-stick", {
      "GET /api/v1/core/usb-stick/pools": () => json({ pools: [] }),
    });
    expect(await screen.findByText("There is no pool yet")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Make a pool" })).toHaveAttribute(
      "href",
      "/storage/pools/new",
    );
    expect(screen.getByRole("link", { name: "Take in a pool" })).toHaveAttribute(
      "href",
      "/storage/import",
    );
    none.unmount();

    const user = userEvent.setup();
    open(
      "/settings/usb-stick",
      { "POST /api/v1/modules/storage/actions/turn_on": action(turned, "Turn on storage") },
      { states: { storage: "off" } },
    );
    await user.click(await screen.findByRole("button", { name: "Turn on Storage" }));
    await screen.findByRole("dialog");
    expect(turned).toEqual([undefined]);
  });

  it("says why the server doesn't restart after all", async () => {
    const user = userEvent.setup();
    const failed: Partial<Job> = {
      id: "job_01",
      state: "failed",
      error: { code: "stick.away", message: "The USB stick isn't plugged in." },
    };
    open("/settings/usb-stick", {
      [`POST /api/v1/core/usb-stick/${id}/actions/use_pool`]: action([], "Move the data"),
      "GET /api/v1/jobs/job_01": () => json(failed),
    });
    await user.click(await screen.findByRole("radio", { name: /^tank/ }));
    await user.click(screen.getByRole("button", { name: "Move the data to tank" }));
    await user.click(
      within(await screen.findByRole("dialog")).getByRole("button", { name: "Apply" }),
    );
    expect(await screen.findByText("The server doesn't restart")).toBeInTheDocument();
    expect(screen.getByText("The USB stick isn't plugged in.")).toBeInTheDocument();
    expect(loaded).toEqual([]);
    // The way back to the choices.
    await user.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByRole("radio", { name: /^tank/ })).toBeInTheDocument();
  });

  it("brings a server back whose stick broke", async () => {
    const user = userEvent.setup();
    const sent: unknown[] = [];
    open("/settings/usb-stick", {
      "GET /api/v1/core/usb-stick/pools": () =>
        json({
          pools: [
            tank,
            old,
            {
              ...old,
              id: "pool_04",
              name: "later",
              server: { name: "nas2", racksail: "9.0.0", newer: true },
            },
          ],
        }),
      [`POST /api/v1/core/usb-stick/${id}/actions/bring_back`]: action(sent, "Bring nas1 back"),
    });
    await user.click(await screen.findByRole("radio", { name: /^One whose stick broke/ }));
    // Only pools with a server are there, and one that ran a newer Racksail can't come back.
    expect(screen.queryByRole("radio", { name: /^tank/ })).toBeNull();
    expect(screen.getByRole("radio", { name: /^later/ })).toBeDisabled();
    expect(screen.getByText(/It ran Racksail 9\.0\.0/)).toBeInTheDocument();
    await user.click(screen.getByRole("radio", { name: /^old/ }));
    await user.click(screen.getByRole("button", { name: "Bring nas1 back" }));
    await user.click(
      within(await screen.findByRole("dialog")).getByRole("button", { name: "Apply" }),
    );
    expect(await screen.findByRole("heading", { name: "nas1 comes back" })).toBeInTheDocument();
    expect(sent).toEqual([{ pool: "pool_02" }]);
    expect(applied).toBe(1);
  });

  it("brings the settings back from a file, once its key opens it", async () => {
    const user = userEvent.setup();
    const asked: unknown[] = [];
    let uploaded = 0;
    open("/settings/usb-stick", {
      "PUT /api/v1/core/usb-stick/copy": async (request) => {
        uploaded = (await request.arrayBuffer()).byteLength;
        expect(request.headers.get("Content-Type")).toBe("application/octet-stream");
        return new Response(null, { status: 204 });
      },
      "POST /api/v1/core/usb-stick/restore": async (request) => {
        const body = (await request.json()) as { key: string };
        const dryRun = new URL(request.url).searchParams.get("dryRun") === "true";
        asked.push({ ...body, dryRun });
        return body.key === "right"
          ? new Response(null, { status: 204 })
          : problem(422, "backups.copy_key");
      },
      "GET /api/v1/core/usb-stick": () => json({ items: [stick()] }),
    });
    await user.click(await screen.findByRole("radio", { name: /^One whose data is lost/ }));
    const restore = await screen.findByRole("button", { name: "Bring the settings back" });
    await user.click(restore);
    expect(screen.getByLabelText("File")).toHaveAccessibleDescription(/Choose the file\./);
    await user.upload(
      screen.getByLabelText("File"),
      new File(["age-encryption.org"], "settings.age"),
    );
    await user.type(screen.getByRole("textbox", { name: "Backup key" }), "wrong");
    await user.click(restore);
    expect(await screen.findByText("The settings couldn't be brought back")).toBeInTheDocument();
    expect(uploaded).toBe(18);
    await user.clear(screen.getByRole("textbox", { name: "Backup key" }));
    await user.type(screen.getByRole("textbox", { name: "Backup key" }), " right ");
    await user.click(restore);
    const dialog = await screen.findByRole("alertdialog");
    expect(asked).toEqual([
      { from: "upload", key: "wrong", dryRun: true },
      { from: "upload", key: "right", dryRun: true },
    ]);
    await user.click(within(dialog).getByRole("button", { name: "Bring the settings back" }));
    expect(
      await screen.findByRole("heading", { name: "The panel restarts with the settings it got" }),
    ).toBeInTheDocument();
    expect(asked).toHaveLength(3);
  });

  it("only asks for a pool once the settings are back", async () => {
    open("/settings/usb-stick", {}, { now: stick({ restored: true }) });
    expect(await screen.findByText("The settings are back")).toBeInTheDocument();
    expect(await screen.findByRole("radio", { name: /^tank/ })).toBeInTheDocument();
    expect(screen.queryByRole("radio", { name: /^One whose stick broke/ })).toBeNull();
  });
});

describe("the USB stick's page", () => {
  it("shows where the data is, the stick, the login and the copy", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const logins: unknown[] = [];
    const saved: string[] = [];
    vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:copy");
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      saved.push(this.download);
    });
    const { container } = open(
      "/settings/usb-stick",
      {
        "PUT /api/v1/core/usb-stick/login": async (request) => {
          logins.push(await request.json());
          return new Response(null, { status: 204 });
        },
        "GET /api/v1/core/usb-stick/copy": () =>
          new Response("age", {
            headers: {
              "Content-Type": "application/octet-stream",
              "Content-Disposition": 'attachment; filename="nas1-settings-20261215.age"',
            },
          }),
      },
      { now: kept({ copiedAt: "2026-12-15T09:00:00Z", copyKey: "7f3a-91c2", degraded: true }) },
    );
    expect(await screen.findByRole("heading", { level: 1, name: "USB stick" })).toBeInTheDocument();
    expect(await screen.findByRole("link", { name: "tank" })).toHaveAttribute(
      "href",
      "/storage/pools/pool_01",
    );
    expect(screen.getByText("tank lacked a disk when the server started")).toBeInTheDocument();
    expect(screen.getByText(/The stick is plugged in/)).toBeInTheDocument();
    expect(screen.getByText(/7f3a-91c2/)).toBeInTheDocument();
    // Nothing is in memory only, so nothing warns of it.
    expect(screen.queryByRole("region", { name: "Nothing is kept yet" })).toBeNull();
    expect(await axeViolations(container)).toEqual([]);

    const login = screen.getByRole("region", { name: "Login for SSH and the server's screen" });
    expect(within(login).getByRole("textbox", { name: "Login name" })).toHaveValue("ada");
    await user.type(within(login).getByLabelText("Password"), "correct horse battery");
    await user.click(within(login).getByRole("button", { name: "Save the login" }));
    await waitFor(() =>
      expect(logins).toEqual([{ username: "ada", password: "correct horse battery" }]),
    );
    await waitFor(() => expect(within(login).getByLabelText("Password")).toHaveValue(""));

    await user.click(screen.getByRole("button", { name: "Download a copy" }));
    await waitFor(() => expect(saved).toEqual(["nas1-settings-20261215.age"]));
  });

  it("leads to what a copy needs first", async () => {
    const off = open(
      "/settings/usb-stick",
      {},
      {
        now: kept({
          copyProblem: { code: "capabilities.unavailable", message: "Backups is off." },
        }),
        states: { storage: "on", backups: "off" },
      },
    );
    expect(await screen.findByText("Backups is off.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Turn on Backups" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Download a copy" })).toBeNull();
    off.unmount();
    open(
      "/settings/usb-stick",
      {},
      { now: kept({ copyProblem: { code: "backups.no_key", message: "There is no key yet." } }) },
    );
    expect(await screen.findByRole("link", { name: "Make the backup key" })).toHaveAttribute(
      "href",
      "/backups/key",
    );
    expect(screen.queryByRole("button", { name: "Download a copy" })).toBeNull();
  });

  it("moves the data to another pool, never the one it is on", async () => {
    const user = userEvent.setup();
    const sent: unknown[] = [];
    open(
      "/settings/usb-stick",
      {
        "GET /api/v1/core/usb-stick/pools": () =>
          json({
            pools: [
              { ...tank, current: true, usable: false },
              { ...tank, id: "pool_05", name: "fast" },
            ],
          }),
        [`POST /api/v1/core/usb-stick/${id}/actions/use_pool`]: action(sent, "Move the data"),
      },
      { now: kept() },
    );
    await user.click(await screen.findByRole("button", { name: "Move it to another pool" }));
    await user.click(await screen.findByRole("radio", { name: /^fast/ }));
    expect(screen.queryByRole("radio", { name: /^tank/ })).toBeNull();
    const data = screen.getByRole("region", { name: "The server's own data" });
    expect(within(data).queryByRole("textbox", { name: "Login name" })).toBeNull();
    await user.click(within(data).getByRole("button", { name: "Move the data to fast" }));
    await screen.findByRole("dialog");
    expect(sent).toEqual([{ pool: "pool_05" }]);
  });

  it("makes a spare stick of another one, and says when it can be pulled out", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const sent: unknown[] = [];
    let job: Partial<Job> = { id: "job_01", state: "running" };
    const sticks: SpareChoice[] = [
      {
        id: "usb-SanDisk_Ultra_01-0:0",
        model: "SanDisk Ultra",
        sizeBytes: 32e9,
        labels: ["PHOTOS"],
        usable: true,
      },
      {
        id: "usb-Generic_Flash_02-0:0",
        sizeBytes: 1e9,
        usable: false,
        problem: { code: "stick.spare_small", message: "The stick Flash is too small." },
      },
    ];
    const { live, sources } = fakeLive();
    const { container } = open(
      "/settings/usb-stick",
      {
        "GET /api/v1/core/usb-stick/spares": () => json({ sticks }),
        [`POST /api/v1/core/usb-stick/${id}/actions/make_spare`]: action(sent, "Make a spare"),
        "GET /api/v1/jobs/job_01": () => json(job),
        "GET /api/v1/jobs/job_01/logs": () => json({ lines: [] }),
      },
      { now: kept(), live },
    );
    const card = await screen.findByRole("region", { name: "Spare stick" });
    const make = await within(card).findByRole("button", { name: "Make a spare stick" });
    expect(make).toBeDisabled();
    expect(within(card).getByRole("radio", { name: /^usb-Generic_Flash/ })).toBeDisabled();
    expect(within(card).getByText(/The stick Flash is too small/)).toBeInTheDocument();
    expect(await axeViolations(container)).toEqual([]);
    await user.click(within(card).getByRole("radio", { name: /^SanDisk Ultra.*PHOTOS/ }));
    await user.click(make);
    await agree(user, "SanDisk Ultra");
    expect(sent).toEqual([{ stick: "usb-SanDisk_Ultra_01-0:0" }]);

    expect(
      await within(card).findByRole("progressbar", { name: "The server writes the spare stick" }),
    ).toBeInTheDocument();
    expect(within(card).queryByRole("radio")).toBeNull();
    job = { ...job, state: "succeeded" };
    const stream = () => sources.find((s) => s.url.includes("job_01") && !s.closed);
    await waitFor(() => expect(stream()).toBeDefined());
    act(() => stream()?.emit("job", job));
    expect(await within(card).findByText("The spare stick is ready")).toBeInTheDocument();
    // Another one can be made right away.
    expect(await within(card).findAllByRole("radio")).toHaveLength(2);
  });

  it("says what a spare stick needs, and why one isn't ready", async () => {
    const user = userEvent.setup();
    const none = open("/settings/usb-stick", {}, { now: kept() });
    expect(await screen.findByText("No other USB stick is plugged in")).toBeInTheDocument();
    none.unmount();
    const away = open("/settings/usb-stick", {}, { now: kept({ present: false }) });
    expect(
      await screen.findByText("The server's own stick has to be plugged in to make a spare one."),
    ).toBeInTheDocument();
    away.unmount();
    open(
      "/settings/usb-stick",
      {
        "GET /api/v1/core/usb-stick/spares": () =>
          json({ sticks: [{ id: "usb-Ultra_01-0:0", sizeBytes: 32e9, usable: true }] }),
        [`POST /api/v1/core/usb-stick/${id}/actions/make_spare`]: action([], "Make a spare"),
        "GET /api/v1/jobs/job_01": () =>
          json({
            id: "job_01",
            state: "failed",
            error: { code: "agent.conflict", message: "A USB stick was pulled out." },
          }),
        "GET /api/v1/jobs/job_01/logs": () => json({ lines: [] }),
      },
      { now: kept() },
    );
    await user.click(await screen.findByRole("radio", { name: /^usb-Ultra_01/ }));
    await user.click(screen.getByRole("button", { name: "Make a spare stick" }));
    await agree(user, "usb-Ultra_01-0:0");
    expect(await screen.findByText("The spare stick isn't ready")).toBeInTheDocument();
    expect(screen.getByText(/A USB stick was pulled out/)).toBeInTheDocument();
  });

  it("says when the stick is away, and when changes wait for it", async () => {
    const first = open("/settings/usb-stick", {}, { now: kept({ present: false }) });
    expect(await screen.findByText("The stick isn't plugged in")).toBeInTheDocument();
    first.unmount();
    open("/settings/usb-stick", {}, { now: kept({ present: false, pending: true }) });
    expect(
      await screen.findByText(/Settings have changed that the stick doesn't have yet/),
    ).toBeInTheDocument();
  });

  it("offers nothing to change to whoever may only look", async () => {
    open(
      "/settings/usb-stick",
      {},
      { now: kept(), can: (permission) => permission !== "core.usb_stick.update" },
    );
    expect(await screen.findByRole("link", { name: "tank" })).toBeInTheDocument();
    for (const name of ["Move it to another pool", "Save the login", "Download a copy"]) {
      expect(screen.queryByRole("button", { name })).toBeNull();
    }
  });

  it("is in the settings only on a server that runs from a stick", async () => {
    const here = open("/settings", {}, { now: kept() });
    expect(await screen.findByRole("link", { name: /^USB stick/ })).toHaveAttribute(
      "href",
      "/settings/usb-stick",
    );
    here.unmount();
    renderShell({
      modules: [],
      messages: shellMessages,
      api: fakeApi({
        "GET /api/v1/jobs": () => json({ jobs: [] }),
        "GET /api/v1/core/usb-stick": () => json({ items: [] }),
      }),
      path: "/settings",
      session: session(undefined),
    });
    expect(await screen.findByRole("link", { name: /^Updates/ })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /^USB stick/ })).toBeNull();
  });
});

describe("the banner of a server that keeps nothing yet", () => {
  it("is on every screen, and leads to the place to change that", async () => {
    const user = userEvent.setup();
    const { router } = open("/settings", {});
    const banner = await screen.findByRole("region", { name: "Nothing is kept yet" });
    expect(banner).toHaveTextContent("This server keeps nothing yet.");
    await user.click(within(banner).getByRole("link", { name: "Choose a place for its data" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/settings/usb-stick"));
    expect(within(banner).queryByRole("link")).toBeNull();
  });

  it("is gone once the data is on a pool", async () => {
    open("/settings", {}, { now: kept() });
    expect(await screen.findByRole("link", { name: /^USB stick/ })).toBeInTheDocument();
    expect(screen.queryByText(/This server keeps nothing yet/)).toBeNull();
  });
});

describe("the images of a server on a USB stick", () => {
  const updates = {
    items: [
      {
        id: "upd_01",
        kind: "core.update_settings",
        scope: { level: "server" },
        generation: 1,
        revision: 1,
        createdAt: "2026-12-15T10:00:00Z",
        updatedAt: "2026-12-15T10:00:00Z",
        spec: { channel: "stable", automatic: true },
        status: { phase: "ready", version: "1.2.3" },
      },
    ],
  };
  const available = {
    version: "1.2.4+20261220",
    racksail: "1.2.4",
    built: "2026-12-20T08:00:00Z",
    channel: "stable",
    tag: "v1.2.4",
    downloadBytes: 522_000_000,
    compilesZfs: true,
    notesUrl: "https://example.com/notes",
  };
  const openUpdates = (now: Stick, routes: Routes = {}) =>
    open(
      "/settings/updates",
      { "GET /api/v1/core/update-settings": () => json(updates), ...routes },
      { now },
    );

  it("offers a newer one whole, or with Debian's part alone", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const sent: unknown[] = [];
    const { container } = openUpdates(
      kept({ available, checkedAt: "2026-12-21T08:00:00Z" } as Partial<StickStatus>),
      { [`POST /api/v1/core/usb-stick/${id}/actions/install_image`]: action(sent, "Put it on") },
    );
    const card = await screen.findByRole("region", { name: "System image" });
    expect(await within(card).findByText(/1\.2\.4\+20261220 is available/)).toBeInTheDocument();
    expect(within(card).getByText(/Dec 20, 2026/)).toBeInTheDocument();
    expect(await axeViolations(container)).toEqual([]);
    await user.click(within(card).getByRole("button", { name: "Put it on the stick" }));
    await user.click(
      within(await screen.findByRole("dialog")).getByRole("button", { name: "Cancel" }),
    );
    await user.click(within(card).getByRole("button", { name: "Only Debian's updates" }));
    await screen.findByRole("dialog");
    expect(sent).toEqual([
      { version: "1.2.4+20261220", keepRacksail: false },
      { version: "1.2.4+20261220", keepRacksail: true },
    ]);
  });

  it("restarts for the next one when told to, and goes back to the one before", async () => {
    const user = userEvent.setup();
    const restarts: unknown[] = [];
    const back: unknown[] = [];
    openUpdates(kept({ next: "1.2.4+20261220", previous: "1.2.2+20261201" }), {
      [`POST /api/v1/core/usb-stick/${id}/actions/restart`]: action(restarts, "Restart"),
      [`POST /api/v1/core/usb-stick/${id}/actions/go_back`]: action(back, "Go back"),
    });
    const card = await screen.findByRole("region", { name: "System image" });
    await user.click(
      await within(card).findByRole("button", { name: "Go back to 1.2.2+20261201" }),
    );
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(back).toEqual([undefined]);
    await user.click(within(card).getByRole("button", { name: "Restart now" }));
    await user.click(
      within(await screen.findByRole("dialog")).getByRole("button", { name: "Apply" }),
    );
    expect(
      await within(card).findByRole("heading", { name: "The server restarts" }),
    ).toBeInTheDocument();
    expect(restarts).toEqual([undefined]);
    expect(applied).toBe(1);
  });

  it("says what became of an image: tried, picked, or gone back from", async () => {
    const trial = openUpdates(
      kept({ image: "1.2.4+20261220", previous: "1.2.3+20261215", trial: true }),
    );
    expect(await screen.findByText("The server tries 1.2.4+20261220")).toBeInTheDocument();
    trial.unmount();
    const user = userEvent.setup();
    const keep: unknown[] = [];
    const picked = openUpdates(kept({ chosen: true, previous: "1.2.4+20261220" }), {
      [`POST /api/v1/core/usb-stick/${id}/actions/keep_image`]: action(keep, "Keep it"),
    });
    await user.click(await screen.findByRole("button", { name: "Keep this image" }));
    await screen.findByRole("dialog");
    expect(keep).toHaveLength(1);
    picked.unmount();
    openUpdates(kept({ wentBack: { image: "1.2.4+20261220", reason: "The panel didn't start." } }));
    expect(
      await screen.findByText(
        "1.2.4+20261220 didn't work, so the server went back to the image before",
      ),
    ).toBeInTheDocument();
    expect(screen.getByText("The panel didn't start.")).toBeInTheDocument();
  });

  it("has nothing to install while the server keeps nothing", async () => {
    openUpdates(stick({ available } as Partial<StickStatus>));
    expect(
      await screen.findByText("The server gets new images once its own data has a pool."),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Put it on the stick" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Look for a new image" })).toBeNull();
  });

  it("isn't there on a server with a system disk", async () => {
    let asked = false;
    renderShell({
      modules: [],
      messages: shellMessages,
      api: fakeApi({
        "GET /api/v1/jobs": () => json({ jobs: [] }),
        "GET /api/v1/core/update-settings": () => json(updates),
        "GET /api/v1/core/usb-stick": () => {
          asked = true;
          return json({ items: [] });
        },
      }),
      path: "/settings/updates",
      session: session(undefined),
    });
    expect(await screen.findByRole("region", { name: "Releases" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "System image" })).toBeNull();
    expect(asked).toBe(false);
  });
});
