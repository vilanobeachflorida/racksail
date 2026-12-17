import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { describe, expect, it, vi } from "vitest";
import identityMessages from "@/app/identity/messages/en.json";
import { SessionProvider } from "@/app/identity/session";
import { StepUpProvider } from "@/app/identity/step-up";
import * as settings from "@/app/settings/change-flow";
import { Button } from "@/design/components/ui/button";
import type { ApiClient } from "@/lib/api/client";
import type { PanelSession } from "@/lib/api/session";
import { shellMessages } from "@/lib/i18n";
import { ChangeDialog as BuilderDialog, useChange } from "@/modules/builder/change";
import builderMessages from "@/modules/builder/screens/messages/en.json";
import { fakeApi, json, renderWithProviders } from "@/test/render";
import { changeSet } from "@/test/resources";
import screenMessages from "../messages/en.json";
import { ChangeDialog } from "./dialog";
import { useChangeFlow } from "./flow";

const preview = changeSet({ id: "chg_preview", title: "Make a pool writable" });
const applied = changeSet({ ...preview, state: "applied", dryRun: false });

const ada: PanelSession = {
  user: { id: "user_1", name: "Ada Lovelace", username: "ada", home: { level: "server" } },
  permissions: ["*"],
  modules: {},
  stepUpMethods: ["password"],
  accounts: [],
};

interface Asks {
  onApplied: () => void;
}

/** The dialog of the screens and the modules. */
function Screens({ onApplied }: Asks) {
  const flow = useChangeFlow({ onApplied });
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button
        onClick={() => {
          flow.show(preview);
          setOpen(true);
        }}
      >
        Change it
      </Button>
      <ChangeDialog open={open} onOpenChange={setOpen} title={preview.title} flow={flow} />
    </>
  );
}

/** The settings' own. */
function Settings({ onApplied }: Asks) {
  const flow = settings.useChangeFlow({ onApplied });
  return (
    <>
      <Button onClick={() => void flow.preview(async () => preview)}>Change it</Button>
      <settings.ChangeDialog flow={flow} />
    </>
  );
}

/** The builder's. */
function Builder({ onApplied }: Asks) {
  const change = useChange({ onApplied });
  return (
    <>
      <Button onClick={() => void change.preview(async () => preview)}>Change it</Button>
      <BuilderDialog change={change} />
    </>
  );
}

/** A panel that applies the change only for someone who confirmed it's them. */
function careful() {
  const keys: (string | null)[] = [];
  let confirmed = false;
  const api = fakeApi({
    "POST /api/v1/changesets/chg_preview/apply": (request) => {
      keys.push(request.headers.get("Idempotency-Key"));
      return confirmed
        ? json(applied)
        : json({ type: "about:blank", status: 403, code: "auth.step_up_required" }, 403);
    },
    "GET /api/v1/changesets/chg_preview": () => json(applied),
    "POST /api/v1/session/step-up": () => {
      confirmed = true;
      return json({ steppedUpUntil: "2030-01-01T10:00:00Z" });
    },
  });
  return { api, keys };
}

function show(page: ReactNode, api: ApiClient) {
  renderWithProviders(
    <SessionProvider value={{ session: ada, refresh: async () => {} }}>
      <StepUpProvider>{page}</StepUpProvider>
    </SessionProvider>,
    {
      api,
      messages: { ...shellMessages, ...screenMessages, ...identityMessages, ...builderMessages },
    },
  );
}

describe("a change only for someone who confirmed lately that it's them", () => {
  it.each([
    ["the screens", Screens],
    ["the settings", Settings],
    ["the builder", Builder],
  ])("is applied once they did, from %s' dialog", async (_, Page) => {
    const user = userEvent.setup();
    const onApplied = vi.fn();
    const { api, keys } = careful();
    show(<Page onApplied={onApplied} />, api);
    await user.click(screen.getByRole("button", { name: "Change it" }));
    await user.click(await screen.findByRole("button", { name: "Apply" }));
    const confirm = await screen.findByRole("dialog", { name: "Confirm it's you" });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await user.type(
      within(confirm).getByLabelText("Password", { selector: "input" }),
      "my password",
    );
    await user.click(within(confirm).getByRole("button", { name: "Check and continue" }));
    await waitFor(() => expect(onApplied).toHaveBeenCalledOnce());
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    // The same request twice: were the first one applied after all, the
    // second would answer with it.
    expect(keys).toHaveLength(2);
    expect(keys[1]).toBe(keys[0]);
  });

  it.each([
    ["the screens", Screens],
    ["the settings", Settings],
    ["the builder", Builder],
  ])("still waits in %s' dialog when they'd rather not", async (_, Page) => {
    const user = userEvent.setup();
    const onApplied = vi.fn();
    const { api, keys } = careful();
    show(<Page onApplied={onApplied} />, api);
    await user.click(screen.getByRole("button", { name: "Change it" }));
    await user.click(await screen.findByRole("button", { name: "Apply" }));
    const confirm = await screen.findByRole("dialog", { name: "Confirm it's you" });
    await user.click(within(confirm).getByRole("button", { name: "Cancel" }));
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Confirm it's you" })).not.toBeInTheDocument(),
    );
    expect(await screen.findByRole("button", { name: "Apply" })).toBeEnabled();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(onApplied).not.toHaveBeenCalled();
    expect(keys).toHaveLength(1);
  });
});
