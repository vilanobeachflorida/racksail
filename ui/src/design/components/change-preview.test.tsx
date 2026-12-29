import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { type ChangeSet, confirmationTarget, resourceTitle } from "@/lib/changes";
import { shellMessages } from "@/lib/i18n";
import { renderWithProviders } from "@/test/render";
import { ChangePreview } from "./change-preview";

const base: ChangeSet = {
  id: "chg_1",
  title: "Create example.com",
  state: "planned",
  risk: "low",
  createdAt: "2026-10-15T12:00:00Z",
  estimate: { downloadBytes: 26_000_000, diskBytes: 120_000_000, memoryBytes: 64 * 1024 * 1024 },
  changes: [
    {
      op: "create",
      kind: "web.site",
      id: "site_01",
      scope: { level: "account", id: "acct_1" },
      source: { type: "request" },
      diff: [
        { path: "domains[0]", op: "add", after: "example.com" },
        { path: "php.version", op: "replace", before: "8.3", after: "8.4" },
        { path: "database.password", op: "replace", sensitive: true },
      ],
    },
    {
      op: "update",
      kind: "backups.policy",
      id: "bpol_1",
      scope: { level: "account", id: "acct_1" },
      source: { type: "addon", name: "Backup policy 1.2" },
    },
  ],
  effects: [
    {
      type: "download",
      action: "download",
      target: "php8.4-fpm",
      source: "https://packages.sury.org/php",
      downloadBytes: 26_000_000,
    },
    { type: "package", action: "install", target: "php8.4-fpm", detail: "8.4.12" },
    { type: "port", action: "open", target: "tcp/443" },
    {
      type: "service",
      action: "start",
      target: "racksail-site-site_01.service",
      memoryBytes: 64 * 1024 * 1024,
    },
  ],
  contributions: [
    {
      source: { type: "addon", name: "Backup policy 1.2" },
      summary: "Sends backups to a second destination",
      changes: [1],
    },
  ],
};

describe("the change preview", () => {
  it("says what a removal frees rather than what it uses", () => {
    renderWithProviders(
      <ChangePreview
        changeSet={{
          ...base,
          estimate: { downloadBytes: 0, diskBytes: -320_000_000, memoryBytes: 0 },
          effects: [
            { type: "package", action: "remove", target: "claude-code", diskBytes: -320_000_000 },
          ],
          contributions: [],
        }}
      />,
      { messages: shellMessages },
    );
    expect(screen.getByText(/Frees 320 MB of disk/)).toBeInTheDocument();
  });

  it("says once what several resources do alike", () => {
    const reload = { type: "service", action: "reload", target: "smbd.service" } as const;
    renderWithProviders(
      <ChangePreview
        changeSet={{
          ...base,
          effects: [
            { type: "file", action: "write", target: "/etc/samba/smb.conf" },
            reload,
            { type: "file", action: "write", target: "/etc/samba/smb.conf" },
            reload,
            { ...reload, detail: "for its users" },
          ],
        }}
      />,
    );
    expect(
      screen.getByText("2 changes to resources and 3 changes on the server."),
    ).toBeInTheDocument();
    expect(screen.getAllByText("/etc/samba/smb.conf")).toHaveLength(1);
    expect(screen.getAllByText("smbd.service")).toHaveLength(2);
  });

  it("shows changes field by field, effects on the server and what add-ons added", async () => {
    const onApply = vi.fn();
    renderWithProviders(
      <ChangePreview
        changeSet={base}
        onApply={onApply}
        kindLabel={(k) => (k === "web.site" ? "Site" : k)}
      />,
    );
    expect(screen.getByRole("heading", { name: "Create example.com" })).toBeInTheDocument();
    expect(screen.getByText("Low risk")).toBeInTheDocument();
    expect(
      screen.getByText("2 changes to resources and 4 changes on the server."),
    ).toBeInTheDocument();
    expect(screen.getByText("26 MB", { selector: "dd" })).toBeInTheDocument();
    expect(screen.getByText("64 MiB", { selector: "dd" })).toBeInTheDocument();

    const fields = screen.getByRole("list", { name: "Changed fields" });
    expect(within(fields).getByText("domains[0]")).toBeInTheDocument();
    expect(within(fields).getByText("8.3").tagName).toBe("DEL");
    expect(within(fields).getByText("8.4").tagName).toBe("INS");
    expect(within(fields).getByText("hidden")).toBeInTheDocument();
    expect(screen.getAllByText("Added by Backup policy 1.2")).toHaveLength(1);

    expect(screen.getByRole("heading", { name: "Downloads" })).toBeInTheDocument();
    expect(screen.getByText("From https://packages.sury.org/php")).toBeInTheDocument();
    expect(screen.getByText("tcp/443")).toBeInTheDocument();
    expect(screen.getByText("Sends backups to a second destination")).toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: "Apply" }));
    expect(onApply).toHaveBeenCalled();
  });

  it("names contributors as the screen says, or by their labels", () => {
    const hook = "web.site.create.plan";
    const contributed: ChangeSet = {
      ...base,
      changes: [
        ...(base.changes ?? []).slice(0, 1),
        {
          op: "create",
          kind: "dns.record",
          id: "rec_1",
          scope: { level: "account", id: "acct_1" },
          source: { type: "module", name: "dns", hook },
        },
      ],
      effects: [{ type: "process", action: "reload", target: "nginx", contributor: "addon:cdn" }],
      contributions: [
        { source: { type: "addon", name: "cdn", hook, label: "CDN 1.2" }, summary: "Caches it" },
      ],
      conflicts: [
        {
          resource: "site_01",
          path: "php.version",
          message: "Both set the PHP version",
          sources: [
            { type: "module", name: "dns", hook },
            { type: "addon", name: "cdn", hook, label: "CDN 1.2" },
          ],
        },
      ],
    };
    const { unmount } = renderWithProviders(<ChangePreview changeSet={contributed} />);
    // Without names from the screen, labels go before ids.
    expect(screen.getByText("Caches it").previousSibling).toHaveTextContent("CDN 1.2");
    unmount();

    const names: Record<string, string> = { "module:dns": "DNS", "addon:cdn": "Content delivery" };
    renderWithProviders(
      <ChangePreview
        changeSet={contributed}
        sourceLabel={(source) => names[`${source.type}:${source.name}`] ?? "?"}
      />,
    );
    expect(screen.getByText("Added by DNS")).toBeInTheDocument();
    expect(screen.getByText("Added by Content delivery")).toBeInTheDocument();
    expect(screen.getByText("Caches it").previousSibling).toHaveTextContent("Content delivery");
    expect(screen.getByRole("alert")).toHaveTextContent("DNS and Content delivery");
  });

  it("won't apply while contributions conflict", () => {
    renderWithProviders(
      <ChangePreview
        changeSet={{
          ...base,
          conflicts: [
            {
              resource: "site_01",
              path: "php.version",
              message: "Both set the PHP version",
              sources: [
                { type: "addon", name: "a" },
                { type: "addon", name: "b" },
              ],
            },
          ],
        }}
        onApply={() => {}}
      />,
    );
    const conflict = screen.getByRole("alert");
    expect(conflict).toHaveAttribute("data-critical");
    expect(conflict).toHaveTextContent("1 conflict between hooks and add-ons");
    expect(screen.getByRole("button", { name: "Apply" })).toBeDisabled();
  });

  const deletion: ChangeSet = {
    ...base,
    title: "Delete the site",
    risk: "critical",
    snapshot: true,
    changes: [
      {
        op: "delete",
        kind: "web.site",
        id: "site_01",
        scope: { level: "account", id: "acct_1" },
        source: { type: "request" },
        before: { domain: "example.com", php: { version: "8.4" } },
      },
    ],
    effects: [
      {
        type: "file",
        action: "delete",
        target: "/srv/racksail/accounts/acct/sites/example.com",
        destructive: true,
      },
    ],
  };

  it("asks before removing data, with the resource's name typed for critical changes", async () => {
    const onApply = vi.fn();
    renderWithProviders(
      <ChangePreview
        changeSet={deletion}
        resourceName={(c) => resourceTitle(c, "domain")}
        onApply={onApply}
      />,
    );
    expect(screen.getByText("This change removes data in 1 place")).toBeInTheDocument();
    expect(
      screen.getByText("A snapshot is taken first, so what's removed can be restored."),
    ).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Apply" }));
    // The question is the change, and its button repeats it.
    const dialog = await screen.findByRole("alertdialog", { name: "Delete the site?" });
    expect(dialog).toHaveTextContent(
      "This change removes data in 1 place. A snapshot is taken first, so it can be restored.",
    );
    expect(dialog).toHaveTextContent("Type example.com to confirm");
    const confirm = within(dialog).getByRole("button", { name: "Delete the site" });
    expect(confirm).toBeDisabled();
    // The change set's title isn't the resource's name.
    await userEvent.type(within(dialog).getByRole("textbox"), "Delete the site");
    expect(confirm).toBeDisabled();
    await userEvent.clear(within(dialog).getByRole("textbox"));
    await userEvent.type(within(dialog).getByRole("textbox"), "example.com");
    await userEvent.click(confirm);
    expect(onApply).toHaveBeenCalled();
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
  });

  it("says what a change removes in one message, which translators can reorder", async () => {
    renderWithProviders(<ChangePreview changeSet={deletion} onApply={() => {}} />, {
      messages: {
        ...shellMessages,
        "design.preview.effectLine":
          "{target} ({action}){hasDetail, select, yes {: {detail}} other {}}",
      },
    });
    await userEvent.click(screen.getByRole("button", { name: "Apply" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByRole("listitem")).toHaveTextContent(
      /^\/srv\/racksail\/accounts\/acct\/sites\/example\.com \(Delete\)$/,
    );
  });

  it("says what a risky change does when it removes no data", async () => {
    const user = userEvent.setup();
    const key: ChangeSet = {
      ...base,
      title: "Keep the backup key b02a-a0e2",
      risk: "high",
      effects: [],
      changes: [
        {
          op: "update",
          kind: "backups.key",
          id: "bkey_1",
          scope: { level: "server" },
          source: { type: "request" },
        },
      ],
    };
    const { unmount } = renderWithProviders(<ChangePreview changeSet={key} onApply={() => {}} />);
    await user.click(screen.getByRole("button", { name: "Apply" }));
    let dialog = await screen.findByRole("alertdialog", {
      name: "Keep the backup key b02a-a0e2?",
    });
    expect(dialog).toHaveTextContent("This is a high-risk change. It removes no data.");
    expect(dialog).not.toHaveTextContent("restored");
    expect(
      within(dialog).getByRole("button", { name: "Keep the backup key b02a-a0e2" }),
    ).toBeEnabled();
    unmount();

    // Deleting resources that hold no data on the server says so.
    renderWithProviders(
      <ChangePreview
        changeSet={{
          ...deletion,
          title: "Delete the zone example.com",
          snapshot: false,
          effects: [{ type: "file", action: "write", target: "/etc/racksail/zones" }],
        }}
        confirmText="example.com"
        onApply={() => {}}
      />,
    );
    await user.click(screen.getByRole("button", { name: "Apply" }));
    dialog = await screen.findByRole("alertdialog", { name: "Delete the zone example.com?" });
    expect(dialog).toHaveTextContent(
      "This change deletes 1 resource but removes no data on the server.",
    );
  });

  it("names actions, kinds and resources as people know them, and effects in words", () => {
    renderWithProviders(
      <ChangePreview
        changeSet={{
          ...base,
          title: "Turn on the All-in-one profile",
          changes: [
            {
              op: "action",
              action: "turn_on",
              kind: "core.module",
              id: "mod_01m8t9hfwgfw5bc1azqcx0xybq",
              scope: { level: "server" },
              source: { type: "request" },
              before: { module: "web", enabled: false },
              after: { module: "web", enabled: true },
            },
            {
              op: "action",
              action: "rotate_dkim",
              kind: "mail.domain",
              id: "mdom_1",
              scope: { level: "server" },
              source: { type: "request" },
            },
          ],
          effects: [
            { type: "service", action: "enable", target: "racksail-web.service" },
            { type: "package", action: "update-index", target: "apt" },
          ],
        }}
        kindLabel={(kind) => (kind === "core.module" ? "Module" : kind)}
        actionLabel={(change) => (change.action === "turn_on" ? "Turn on" : "?")}
        resourceLabel={(change) => (change.kind === "core.module" ? "Web hosting" : change.id)}
        onApply={() => {}}
      />,
    );
    const resources = screen.getByRole("heading", { name: "Resources" })
      .parentElement as HTMLElement;
    const [module, domain] = within(resources).getAllByRole("listitem");
    expect(module).toHaveTextContent(/^Turn onModuleWeb hosting$/);
    expect(module).not.toHaveTextContent("mod_01");
    // Without a name the resource shows by its id.
    expect(within(domain as HTMLElement).getByText("mdom_1").tagName).toBe("CODE");
    // Turning a service on says so in the panel's words, and an action the
    // catalogs don't name reads as words rather than as its code.
    const server = screen.getByRole("heading", { name: "On the server" })
      .parentElement as HTMLElement;
    expect(within(server).getByText("Turn on")).toBeInTheDocument();
    expect(within(server).getByText("Update index")).toBeInTheDocument();
    expect(screen.queryByText(/Enable|update-index|turn_on/)).not.toBeInTheDocument();
  });

  it("puts an action without a label in words", () => {
    renderWithProviders(
      <ChangePreview
        changeSet={{
          ...base,
          changes: [
            {
              op: "action",
              action: "upgrade_os",
              kind: "core.update_settings",
              id: "upd_1",
              scope: { level: "server" },
              source: { type: "request" },
            },
          ],
          effects: [],
        }}
        onApply={() => {}}
      />,
    );
    expect(screen.getByText("Upgrade os")).toBeInTheDocument();
  });

  it("asks for the id of a resource without a name", async () => {
    renderWithProviders(<ChangePreview changeSet={deletion} onApply={() => {}} />);
    await userEvent.click(screen.getByRole("button", { name: "Apply" }));
    expect(await screen.findByRole("alertdialog")).toHaveTextContent("Type site_01 to confirm");
  });

  it("says on its Apply button whether applying asks to confirm first", () => {
    const { unmount } = renderWithProviders(<ChangePreview changeSet={base} onApply={() => {}} />);
    expect(screen.getByRole("button", { name: "Apply" })).not.toHaveAttribute("aria-haspopup");
    unmount();
    renderWithProviders(<ChangePreview changeSet={deletion} onApply={() => {}} />);
    expect(screen.getByRole("button", { name: "Apply" })).toHaveAttribute(
      "aria-haspopup",
      "dialog",
    );
  });

  it("names the resource a change set is about", () => {
    const update = base.changes?.[1];
    expect(confirmationTarget(deletion)?.id).toBe("site_01");
    expect(
      confirmationTarget({ ...base, changes: update ? [update, ...(base.changes ?? [])] : [] })?.id,
    ).toBe("site_01");
    expect(confirmationTarget({ ...base, changes: [] })).toBeUndefined();
    const change = deletion.changes?.[0];
    expect(change && resourceTitle(change, "php.version")).toBe("8.4");
    expect(change && resourceTitle(change, "missing")).toBe("site_01");
    expect(change && resourceTitle(change)).toBe("site_01");
  });

  it("offers undo once applied", async () => {
    const onUndo = vi.fn();
    renderWithProviders(
      <ChangePreview changeSet={{ ...base, state: "applied" }} onUndo={onUndo} />,
    );
    expect(screen.getByText("Applied")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Apply" })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Undo" }));
    expect(onUndo).toHaveBeenCalled();
  });
});
