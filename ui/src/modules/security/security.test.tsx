import { parse } from "@formatjs/icu-messageformat-parser";
import { screen, waitFor } from "@testing-library/react";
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

  it("lists findings and quarantines one", async () => {
    let quarantined = "";
    const api = fakeApi({
      "GET /api/v1/security/findings": reply({ items: [finding] }),
      "POST /api/v1/security/findings/f0123456789abcdef01234567/quarantine": (request) => {
        quarantined = new URL(request.url).pathname;
        return reply({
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
        })();
      },
    });
    renderShell({
      modules: [security],
      messages: { ...shellMessages, ...entry },
      path: "/security/findings",
      api,
      states: { security: "on" },
    });
    expect(await screen.findByText(finding.path)).toBeTruthy();
    expect(screen.getByText(finding.title)).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Quarantine" }));
    await waitFor(() => expect(quarantined).toContain("/quarantine"));
  });
});
