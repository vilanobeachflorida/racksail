import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import screenMessages from "@/app/screens/messages/en.json";
import { toast } from "@/design/components/ui/toaster";
import { ApiError } from "@/lib/api/client";
import { shellMessages } from "@/lib/i18n";
import { fakeApi, json, renderWithProviders } from "@/test/render";
import { changeSet } from "@/test/resources";
import {
  ChangeDialog,
  type ChangeRequest,
  type PreviewOptions,
  useChangeFlow,
} from "./change-flow";

const messages = { ...shellMessages, ...screenMessages };

const refused = (code: string, detail: string) =>
  new ApiError(422, { type: "about:blank", status: 422, code, detail });

/** A page with one button that asks for a change, and the change's dialog. */
function Page({ request, options }: { request: ChangeRequest; options?: PreviewOptions }) {
  const flow = useChangeFlow();
  return (
    <>
      <button type="button" onClick={() => void flow.preview(request, options)}>
        Save the setting
      </button>
      <ChangeDialog flow={flow} />
    </>
  );
}

describe("a settings change", () => {
  it("says why it couldn't be previewed in its dialog, until it's closed, rather than in a toast", async () => {
    const user = userEvent.setup();
    const toasted = vi.spyOn(toast, "error");
    renderWithProviders(
      <Page
        request={() =>
          Promise.reject(refused("notify.channel_taken", "A channel called ops exists already."))
        }
      />,
      { messages },
    );
    const button = screen.getByRole("button", { name: "Save the setting" });
    await user.click(button);
    const dialog = await screen.findByRole("dialog", { name: "Preview the change" });
    expect(within(dialog).getByRole("alert")).toHaveTextContent(
      "The change couldn't be previewedA channel called ops exists already.",
    );
    expect(dialog).toHaveAccessibleDescription(/A channel called ops exists already/);
    expect(toasted).not.toHaveBeenCalled();
    // The footer's, before the corner's.
    const [close] = within(dialog).getAllByRole("button", { name: "Close" });
    await user.click(close as HTMLElement);
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    // Focus goes back to what asked for the change.
    await waitFor(() => expect(button).toHaveFocus());
  });

  it("says why it couldn't be applied in its dialog", async () => {
    const user = userEvent.setup();
    const toasted = vi.spyOn(toast, "error");
    let sent = 0;
    renderWithProviders(
      <Page
        request={async (dryRun) => {
          if (dryRun) {
            return changeSet({ title: "Change the setting" });
          }
          sent++;
          throw refused("notify.agent_gone", "The agent didn't answer.");
        }}
        options={{ resend: true }}
      />,
      { messages },
    );
    await user.click(screen.getByRole("button", { name: "Save the setting" }));
    const preview = await screen.findByRole("dialog");
    await user.click(within(preview).getByRole("button", { name: "Apply" }));
    // The dialog still names the change that couldn't be made.
    const dialog = await screen.findByRole("dialog", { name: "Change the setting" });
    expect(within(dialog).getByRole("alert")).toHaveTextContent(
      "The change couldn't be appliedThe agent didn't answer.",
    );
    expect(sent).toBe(1);
    expect(toasted).not.toHaveBeenCalled();
  });

  it("shows what the change would do by now, when that isn't what its preview said", async () => {
    const user = userEvent.setup();
    const applied: string[] = [];
    renderWithProviders(
      <Page request={async () => changeSet({ id: "cs_old", title: "Restart the server" })} />,
      {
        messages,
        api: fakeApi({
          "POST /api/v1/changesets/cs_old/apply": () =>
            new Response(
              JSON.stringify({
                type: "about:blank",
                status: 409,
                code: "changeset.preview_stale",
                params: { preview: "cs_new" },
              }),
              { status: 409, headers: { "Content-Type": "application/problem+json" } },
            ),
          "GET /api/v1/changesets/cs_new": () =>
            json(changeSet({ id: "cs_new", title: "Restart the server now" })),
          "POST /api/v1/changesets/cs_new/apply": () => {
            applied.push("cs_new");
            return json(changeSet({ id: "cs_new", title: "Restart the server now" }));
          },
        }),
      },
    );
    await user.click(screen.getByRole("button", { name: "Save the setting" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).queryByText(/Something changed since/)).toBeNull();
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    expect(await within(dialog).findByText(/Something changed since/)).toBeInTheDocument();
    expect(within(dialog).getByText("Restart the server now")).toBeInTheDocument();
    expect(applied).toEqual([]);
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(applied).toEqual(["cs_new"]);
  });

  it("leaves what the page shows under its fields to the page, and the rest to its dialog", async () => {
    const user = userEvent.setup();
    function Form() {
      const [problem, setProblem] = useState<string | null>(null);
      const flow = useChangeFlow();
      return (
        <>
          <label>
            Name
            <input aria-invalid={problem ? true : undefined} aria-describedby="problem" />
          </label>
          {problem ? <p id="problem">{problem}</p> : null}
          <button
            type="button"
            onClick={() =>
              void flow.preview(
                () => Promise.reject(refused(problem ? "notify.other" : "notify.bad_name", "Bad.")),
                {
                  showProblem: (error) => {
                    if (error instanceof ApiError && error.code === "notify.bad_name") {
                      setProblem("The name has to start with a letter.");
                      return true;
                    }
                    return false;
                  },
                },
              )
            }
          >
            Save the setting
          </button>
          <ChangeDialog flow={flow} />
        </>
      );
    }
    renderWithProviders(<Form />, { messages });
    await user.click(screen.getByRole("button", { name: "Save the setting" }));
    expect(await screen.findByRole("textbox", { name: "Name" })).toHaveAccessibleDescription(
      "The name has to start with a letter.",
    );
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    // What the page doesn't show, the dialog does.
    await user.click(screen.getByRole("button", { name: "Save the setting" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("The change couldn't be previewed");
  });
});
