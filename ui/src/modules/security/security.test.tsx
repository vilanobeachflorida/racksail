import { parse } from "@formatjs/icu-messageformat-parser";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { shellMessages } from "@/lib/i18n";
import type { ResourceCommandContext } from "@/modules/types";
import { fakeApi, renderShell } from "@/test/render";
import type { Finding } from "./api";
import security from "./index";
import entryWords from "./messages/en.json";
import errors from "./messages/errors/en.json";
import restWords from "./messages/rest/en.json";
import rest from "./rest";
import screens from "./screens/messages/en.json";

const entry = { ...entryWords, ...restWords };

const account = "acct_01jq0000000000000000000001";

const finding: Finding = {
  id: "f0123456789abcdef01234567",
  account,
  scope: { level: "account", id: account },
  path: "sites/blog/wp-content/uploads/thumb.php",
  engine: "rules",
  rule: "php.shell.wso",
  title: "The WSO (Web Shell by oRb) shell",
  severity: "critical",
  state: "open",
  firstSeen: "2026-11-09T03:00:00Z",
  lastSeen: "2026-11-10T03:00:00Z",
};

function reply(body: unknown) {
  return () =>
    new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

describe("security scanning", () => {
  it("keeps the screens' words and the errors' apart from what loads with the shell, all valid", () => {
    const broken: string[] = [];
    const check = (catalog: Record<string, string>, prefix: string) => {
      for (const [id, text] of Object.entries(catalog)) {
        expect(id.startsWith(prefix), id).toBe(true);
        try {
          parse(text, { requiresOtherClause: true });
        } catch (error) {
          broken.push(`${id}: ${(error as Error).message}`);
        }
      }
    };
    check(entry, "security.");
    check(screens, "security.");
    check(errors, "error.security.");
    expect(broken).toEqual([]);
    const ids = [entry, screens, errors].flatMap((catalog) => Object.keys(catalog));
    expect(ids.filter((id, i) => ids.indexOf(id) !== i)).toEqual([]);
  });

  it("has words for every inbox item it offers actions for", () => {
    for (const group of rest.inbox ?? []) {
      for (const code of group.codes) {
        expect(Object.keys(restWords)).toContain(`security.inbox.${code}`);
      }
    }
  });

  it("opens a site's security tab from the command bar", () => {
    const command = rest.resourceCommands?.find((c) => c.id === "site-findings");
    expect(command?.kinds).toEqual(["web.site"]);
    expect(Object.keys(restWords)).toContain(command?.label.id);
    const navigate = vi.fn();
    void command?.run({
      navigate,
      kind: "web.site",
      resource: { id: "site_01jq0000000000000000000001" },
    } as unknown as ResourceCommandContext);
    expect(navigate).toHaveBeenCalledWith(
      "/web/sites/site_01jq0000000000000000000001?tab=security.findings",
    );
  });

  it("names each screen and shows the module only to those who may read findings", () => {
    const titles = (security.routes ?? []).map((r) => r.title.id);
    expect(new Set(titles).size).toBe(titles.length);
    for (const id of titles) {
      expect(Object.keys(entryWords)).toContain(id);
    }
    expect((security.nav ?? []).map((n) => n.permission)).toEqual(["security.finding.read"]);
  });

  it("lists findings a page at a time", async () => {
    const cursors: string[] = [];
    const next = { ...finding, id: "f0123456789abcdef01234568", path: "sites/blog/old.php" };
    const api = fakeApi({
      "GET /api/v1/security/findings": (request) => {
        const cursor = new URL(request.url).searchParams.get("cursor") ?? "";
        cursors.push(cursor);
        return reply(cursor === "" ? { items: [finding], next: "page-2" } : { items: [next] })();
      },
    });
    show(api, "/security/findings");
    expect(await screen.findByText(finding.path)).toBeTruthy();
    expect(screen.queryByText(next.path)).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Show more" }));
    expect(await screen.findByText(next.path)).toBeTruthy();
    expect(cursors).toEqual(["", "page-2"]);
    expect(screen.queryByRole("button", { name: "Show more" })).toBeNull();
  });

  it("previews a quarantine, then sends it with the preview's key until it's done", async () => {
    const sent: { dryRun: boolean; key: string | null }[] = [];
    let fail = true;
    const api = fakeApi({
      "GET /api/v1/security/findings": reply({ items: [finding] }),
      "POST /api/v1/security/findings/f0123456789abcdef01234567/quarantine": (request) => {
        const dryRun = new URL(request.url).searchParams.get("dryRun") === "true";
        sent.push({ dryRun, key: request.headers.get("Idempotency-Key") });
        if (!dryRun && fail) {
          fail = false;
          return problem(503, "unavailable");
        }
        return reply(quarantined)();
      },
    });
    show(api, "/security/findings");
    expect(await screen.findByText(finding.path)).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Quarantine" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(
      await within(dialog).findByText(/moves into quarantine.+deleted for good on/),
    ).toBeTruthy();
    expect(sent).toEqual([{ dryRun: true, key: null }]);

    // The first try fails and the dialog stays open; the second is sent
    // with the same key, so the server answers it as one request.
    const confirm = within(dialog).getByRole("button", { name: "Quarantine" });
    await userEvent.click(confirm);
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(screen.getByRole("alertdialog")).toBeTruthy();
    await userEvent.click(within(dialog).getByRole("button", { name: "Quarantine" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(sent).toHaveLength(3);
    const [, first, second] = sent;
    expect(first?.dryRun || second?.dryRun).toBe(false);
    expect(first?.key).toMatch(/^[0-9a-f-]{36}$/);
    expect(second?.key).toBe(first?.key);
  });

  it("says why a preview didn't work and sends nothing until one does", async () => {
    const sent: boolean[] = [];
    const api = fakeApi({
      "GET /api/v1/security/findings": reply({ items: [finding] }),
      "POST /api/v1/security/findings/f0123456789abcdef01234567/state": (request) => {
        sent.push(new URL(request.url).searchParams.get("dryRun") === "true");
        return problem(409, "security.file_moved", { path: finding.path });
      },
    });
    show(api, "/security/findings");
    expect(await screen.findByText(finding.path)).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "It's safe" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(await within(dialog).findByText(/The preview didn't work/)).toBeTruthy();
    await userEvent.click(within(dialog).getByRole("button", { name: "Preview again" }));
    await waitFor(() => expect(sent).toEqual([true, true]));
    expect(await within(dialog).findByText(/The preview didn't work/)).toBeTruthy();
    expect(screen.getByRole("alertdialog")).toBeTruthy();
  });

  it("puts a quarantined file back under another name, previewing each name", async () => {
    const sent: { dryRun: boolean; key: string | null; path: string }[] = [];
    const api = fakeApi({
      "GET /api/v1/security/quarantine": reply({ items: [quarantined] }),
      "POST /api/v1/security/quarantine/q0123456789abcdef01234567/restore": async (request) => {
        const { path } = (await request.json()) as { path: string };
        sent.push({
          dryRun: new URL(request.url).searchParams.get("dryRun") === "true",
          key: request.headers.get("Idempotency-Key"),
          path,
        });
        if (path === quarantined.path) {
          return problem(409, "security.restore_taken", { path });
        }
        return reply({ ...quarantined, path })();
      },
    });
    show(api, "/security/quarantine");
    expect(await screen.findByText(quarantined.path)).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Put back" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(await within(dialog).findByText(/There is a file at/)).toBeTruthy();

    const field = within(dialog).getByLabelText("Put it back at");
    await userEvent.clear(field);
    await userEvent.type(field, "sites/blog/thumb.php.found");
    expect(await within(dialog).findByText(/thumb.php.found is free/)).toBeTruthy();
    await userEvent.click(within(dialog).getByRole("button", { name: "Put back" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    const last = sent.at(-1);
    expect(last).toMatchObject({ dryRun: false, path: "sites/blog/thumb.php.found" });
    expect(last?.key).toMatch(/^[0-9a-f-]{36}$/);
    expect(sent.filter((r) => !r.dryRun)).toHaveLength(1);
  });

  it("shows open findings first and the others on their own tabs", async () => {
    const states: string[] = [];
    const api = fakeApi({
      "GET /api/v1/security/findings": (request) => {
        states.push(new URL(request.url).searchParams.get("state") ?? "all");
        return reply({ items: [] })();
      },
    });
    show(api, "/security/findings");
    expect(await screen.findByText("Nothing needs a look")).toBeTruthy();
    await userEvent.click(screen.getByRole("tab", { name: "Safe" }));
    expect(await screen.findByText("Nothing is marked as safe")).toBeTruthy();
    await userEvent.click(screen.getByRole("tab", { name: "All" }));
    expect(await screen.findByText("Nothing found")).toBeTruthy();
    expect(states).toEqual(["open", "ignored", "all"]);
  });

  it("shows a file inside an upload by its name in the upload, which can't be quarantined", async () => {
    const inUpload: Finding = {
      ...finding,
      path: "sites/blog/uploads/theme.zip",
      entry: "theme/shell.php",
    };
    const api = fakeApi({ "GET /api/v1/security/findings": reply({ items: [inUpload] }) });
    show(api, "/security/findings");
    expect(await screen.findByText("theme/shell.php in sites/blog/uploads/theme.zip")).toBeTruthy();
    expect(screen.getByRole("button", { name: "It's safe" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Quarantine" })).toBeNull();
  });

  it("counts open findings beyond a page as more", async () => {
    const api = fakeApi({
      "GET /api/v1/security/findings": reply({ items: [finding, finding], next: "more" }),
      "GET /api/v1/security/quarantine": reply({ items: [] }),
      "GET /api/v1/security/runs": reply({ items: [] }),
    });
    show(api, "/security");
    expect(await screen.findByText("2+")).toBeTruthy();
    expect(await screen.findByText("0")).toBeTruthy();
  });
});

const quarantined = {
  id: "q0123456789abcdef01234567",
  account,
  scope: finding.scope,
  path: finding.path,
  size: 42,
  sha256: "0".repeat(64),
  mode: 420,
  reason: finding.title,
  at: "2026-11-10T03:01:00Z",
  expires: "2027-02-08T03:01:00Z",
};

function problem(status: number, code: string, params: Record<string, string> = {}) {
  return new Response(JSON.stringify({ title: "Refused", status, code, params }), {
    status,
    headers: { "Content-Type": "application/problem+json" },
  });
}

function show(api: ReturnType<typeof fakeApi>, path: string) {
  renderShell({
    modules: [security],
    messages: { ...shellMessages, ...entry, ...errors },
    path,
    api,
    states: { security: "on" },
  });
}
