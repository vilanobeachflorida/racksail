import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Job } from "@/lib/changes";
import { shellMessages } from "@/lib/i18n";
import { axeTimeout, axeViolations } from "@/test/axe";
import { fakeApi, json, renderShell } from "@/test/render";
import { changeSet } from "@/test/resources";
import { page } from "../identity/page";

const id = "server_01jq0000000000000000000001";

const server = {
  id,
  kind: "core.server",
  scope: { level: "server" },
  generation: 1,
  revision: 1,
  createdAt: "2026-12-15T10:00:00Z",
  updatedAt: "2026-12-15T10:00:00Z",
  spec: {},
  status: { phase: "ready", startedAt: "2026-12-15T10:00:00Z" },
};

type Routes = NonNullable<Parameters<typeof fakeApi>[0]>;

let asked: string[] = [];
let loaded: string[] = [];

/** Answers a preview of one of the two actions, and keeps which was asked for. */
const preview = (action: string, title: string) => (request: Request) => {
  expect(new URL(request.url).searchParams.get("dryRun")).toBe("true");
  asked.push(action);
  return json(
    changeSet({
      title,
      risk: "high",
      changes: [],
      effects: [
        {
          type: "process",
          action: "interrupt",
          target: "Build the parity of tank",
          detail: "goes on by itself once the server is back",
        },
      ],
    }),
  );
};

function open(
  path: string,
  routes: Routes = {},
  can: (permission: string) => boolean = () => true,
) {
  return renderShell({
    modules: [],
    messages: shellMessages,
    path,
    can,
    session: {
      user: { id: "usr_01", name: "Ada", email: "ada@example.com" },
      permissions: ["*"],
    } as unknown as NonNullable<Parameters<typeof renderShell>[0]["session"]>,
    api: fakeApi({
      "GET /api/v1/jobs": () => json({ jobs: [] }),
      "GET /api/v1/events": () => json({ events: [] }),
      "GET /api/v1/kinds": () => json({ kinds: [] }),
      "GET /api/v1/core/server": () => json({ items: [server] }),
      [`POST /api/v1/core/server/${id}/actions/restart`]: preview("restart", "Restart the server"),
      [`POST /api/v1/core/server/${id}/actions/shut_down`]: preview(
        "shut_down",
        "Shut down the server",
      ),
      [`POST /api/v1/changesets/${changeSet().id}/apply`]: () =>
        json({ ...changeSet(), state: "applying", dryRun: false, job: "job_01" }),
      ...routes,
    }),
  });
}

/** Applies the change that is previewed, which asks once more, since it stops everything. */
async function agree(user: ReturnType<typeof userEvent.setup>) {
  const dialog = await screen.findByRole("dialog");
  await user.click(within(dialog).getByRole("button", { name: "Apply" }));
  const sure = await screen.findByRole("alertdialog");
  const [, yes] = within(sure).getAllByRole("button");
  await user.click(yes as HTMLElement);
}

const unavailable = () => new Response("Bad gateway", { status: 502 });

beforeEach(() => {
  asked = [];
  loaded = [];
  vi.spyOn(page, "load").mockImplementation((path) => {
    loaded.push(path);
  });
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe("restarting the server and turning it off", () => {
  it("is a button of the top bar away, says what it breaks into, and waits for the server", {
    timeout: axeTimeout(2) + 20_000,
  }, async () => {
    const user = userEvent.setup();
    let asks = 0;
    const { container } = open("/settings/general", {
      // The panel goes away for the restart, and is back after it.
      "GET /api/v1/jobs/job_01": () =>
        ++asks === 2 ? unavailable() : json({ id: "job_01", state: "succeeded" }),
    });
    await user.click(await screen.findByRole("button", { name: "Restart or shut down" }));
    const menu = await screen.findByRole("menu");
    expect(
      within(menu)
        .getAllByRole("menuitem")
        .map((i) => i.textContent),
    ).toEqual(["Restart the server", "Shut down the server"]);
    await user.click(within(menu).getByRole("menuitem", { name: "Restart the server" }));
    const dialog = await screen.findByRole("dialog");
    expect(asked).toEqual(["restart"]);
    expect(within(dialog).getByText("Build the parity of tank").closest("li")).toHaveTextContent(
      "Interrupt Build the parity of tank · goes on by itself once the server is back",
    );
    expect(await axeViolations(dialog)).toEqual([]);
    await agree(user);
    const waiting = await screen.findByRole("heading", { name: "The server restarts" });
    await waitFor(() => expect(waiting).toHaveFocus());
    expect(await axeViolations(container)).toEqual([]);
    await waitFor(() => expect(loaded).toEqual(["/"]), { timeout: 8000 });
  });

  it("asks once for what the address asks for", async () => {
    const user = userEvent.setup();
    open("/settings/power?action=shut_down");
    const dialog = await screen.findByRole("dialog");
    expect(asked).toEqual(["shut_down"]);
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(asked).toEqual(["shut_down"]);
    expect(screen.getByRole("button", { name: "Shut down" })).toBeEnabled();
    expect(screen.getByText(/^The server started/)).toBeInTheDocument();
  });

  it("says how to turn the server on again once it's off", async () => {
    const user = userEvent.setup();
    let up = true;
    open("/settings/power", {
      "GET /api/v1/jobs/job_01": () =>
        up ? json({ id: "job_01", state: "succeeded" }) : unavailable(),
    });
    await user.click(await screen.findByRole("button", { name: "Shut down" }));
    await agree(user);
    expect(await screen.findByRole("heading", { name: "The server shuts down" })).toHaveFocus();
    up = false;
    expect(
      await screen.findByRole(
        "heading",
        { name: "The server doesn't answer any more" },
        {
          timeout: 5000,
        },
      ),
    ).toBeInTheDocument();
    expect(screen.getByText(/press its power button/)).toBeInTheDocument();
    expect(screen.queryByRole("progressbar")).toBeNull();
    expect(loaded).toEqual([]);
    // Someone turned it on again.
    up = true;
    await waitFor(() => expect(loaded).toEqual(["/"]), { timeout: 5000 });
  });

  it("says why the server doesn't restart after all", async () => {
    const user = userEvent.setup();
    const failed: Partial<Job> = {
      id: "job_01",
      state: "failed",
      error: { code: "agent.packages_changing", message: "Packages are being installed." },
    };
    open("/settings/power", { "GET /api/v1/jobs/job_01": () => json(failed) });
    await user.click(await screen.findByRole("button", { name: "Restart" }));
    await agree(user);
    expect(
      await screen.findByText("The server doesn't restart", {}, { timeout: 5000 }),
    ).toBeInTheDocument();
    expect(screen.getByText("Packages are being installed.")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByRole("button", { name: "Restart" })).toBeEnabled();
  });

  it("sees that the server restarted while the page slept", async () => {
    const user = userEvent.setup();
    let started = server.status.startedAt;
    open("/settings/power", {
      "GET /api/v1/core/server": () =>
        json({ items: [{ ...server, status: { ...server.status, startedAt: started } }] }),
      "GET /api/v1/jobs/job_01": () =>
        json({ id: "job_01", state: "succeeded", createdAt: "2026-12-16T09:00:00Z" }),
    });
    await user.click(await screen.findByRole("button", { name: "Restart" }));
    await agree(user);
    await screen.findByRole("heading", { name: "The server restarts" });
    await new Promise((resolve) => setTimeout(resolve, 2000));
    expect(loaded).toEqual([]);
    // Every answer comes, and the server says that it started since.
    started = "2026-12-16T09:01:00Z";
    await waitFor(() => expect(loaded).toEqual(["/"]), { timeout: 5000 });
  });

  it("says when a restart was called off", async () => {
    const user = userEvent.setup();
    let state = "queued";
    open("/settings/power", { "GET /api/v1/jobs/job_01": () => json({ id: "job_01", state }) });
    await user.click(await screen.findByRole("button", { name: "Restart" }));
    await agree(user);
    await screen.findByRole("heading", { name: "The server restarts" });
    state = "canceled";
    expect(
      await screen.findByText("The server doesn't restart", {}, { timeout: 5000 }),
    ).toBeInTheDocument();
    expect(loaded).toEqual([]);
  });

  it("says when the panel stopped before a restart began", async () => {
    const user = userEvent.setup();
    let asks = 0;
    const lapsed = {
      id: "job_01",
      state: "failed",
      error: { code: "jobs.lapsed", message: "It is too late for it now." },
    };
    open("/settings/power", {
      "GET /api/v1/jobs/job_01": () => {
        asks++;
        return asks === 2
          ? unavailable()
          : json(asks < 2 ? { id: "job_01", state: "queued" } : lapsed);
      },
    });
    await user.click(await screen.findByRole("button", { name: "Restart" }));
    await agree(user);
    expect(
      await screen.findByText("The server doesn't restart", {}, { timeout: 8000 }),
    ).toBeInTheDocument();
    expect(loaded).toEqual([]);
  });

  it("is only for who may, one by one", async () => {
    const user = userEvent.setup();
    const restarts = open(
      "/settings/power?action=shut_down",
      {},
      (p) => p === "core.server.read" || p === "core.server.restart",
    );
    expect(await screen.findByRole("button", { name: "Restart" })).toBeEnabled();
    expect(screen.queryByRole("button", { name: "Shut down" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Restart or shut down" }));
    expect(
      within(await screen.findByRole("menu"))
        .getAllByRole("menuitem")
        .map((i) => i.textContent),
    ).toEqual(["Restart the server"]);
    expect(asked).toEqual([]);
    restarts.unmount();

    open("/settings/power", {}, (p) => p === "core.server.read");
    expect(await screen.findByText(/only someone who manages it can restart it/)).toBeVisible();
    expect(screen.queryByRole("button", { name: "Restart or shut down" })).toBeNull();
  });

  it("is in the person's own menu on phones, and in the command bar", async () => {
    const user = userEvent.setup();
    vi.spyOn(window, "matchMedia").mockImplementation(
      (query) =>
        ({
          matches: false,
          media: query,
          addEventListener: () => {},
          removeEventListener: () => {},
          addListener: () => {},
          removeListener: () => {},
        }) as unknown as MediaQueryList,
    );
    open("/settings/general");
    await user.click(await screen.findByRole("button", { name: /your account: Ada/ }));
    const menu = await screen.findByRole("menu");
    expect(within(menu).getByRole("menuitem", { name: "Shut down the server" })).toHaveAttribute(
      "href",
      "/settings/power?action=shut_down",
    );
    await user.keyboard("{Escape}");
    await user.keyboard("{Control>}k{/Control}");
    // The page behind has choices of its own, which are comboboxes too.
    const bar = await screen.findByRole("dialog", { name: "Command bar" });
    await user.type(within(bar).getByRole("combobox"), "reboot");
    await user.click(await within(bar).findByRole("option", { name: /^Restart the server/ }));
    await screen.findByRole("dialog");
    expect(asked).toEqual(["restart"]);
  });
});
