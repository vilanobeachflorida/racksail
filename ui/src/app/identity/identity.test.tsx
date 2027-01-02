import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { PanelSession } from "@/lib/api/session";
import { shellMessages } from "@/lib/i18n";
import { pseudoMessage } from "@/lib/pseudo";
import { untranslatedText } from "@/test/pseudo";
import { fakeApi, json, renderApp, renderWithProviders } from "@/test/render";
import { kinds } from "@/test/spec-api";
import { secretHints } from "./account/security";
import { auditExportURL } from "./api";
import { ImpersonationBanner } from "./banner";
import identityEnglish from "./messages/en.json";
import { page } from "./page";
import { auditQuery } from "./people/audit";
import { SessionProvider } from "./session";
import { readArrival, Warned } from "./sign-in";
import { readStepUpReturn, StepUpProvider, useStepUp } from "./step-up";
import { initials } from "./user-menu";
import { parseSize, sizeText } from "./util";

const problem = (status: number, code: string, detail = "") =>
  json({ type: "about:blank", status, code, detail }, status);

const shell = {
  "GET /api/v1/health": () => json({ status: "ok", checks: [] }),
  "GET /api/v1/version": () =>
    json({ version: "1.2.3", channel: "stable", goVersion: "go1.27", os: "linux", arch: "arm64" }),
  "GET /api/v1/jobs": () => json({ jobs: [] }),
  "GET /api/v1/events": () => json({ events: [] }),
};

const ada: PanelSession = {
  user: { id: "user_1", name: "Ada Lovelace", username: "ada", home: { level: "server" } },
  permissions: ["*"],
  modules: {},
  stepUpMethods: ["password", "totp"],
  accounts: [],
};

beforeEach(() => {
  window.history.replaceState(null, "", "/");
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe("signing in", () => {
  it("takes a password, then the second step, then opens the panel", async () => {
    let signedIn = false;
    const sent: Record<string, unknown> = {};
    renderApp(
      fakeApi({
        ...shell,
        "GET /api/v1/session": () => (signedIn ? json(ada) : problem(401, "core.unauthenticated")),
        "GET /api/v1/auth/options": () =>
          json({
            setupRequired: false,
            passkeys: false,
            providers: [{ id: "signprov_1", title: "Acme SSO", method: "redirect" }],
          }),
        "POST /api/v1/auth/sign-in": async (r) => {
          sent.first = await r.json();
          return json({
            signedIn: false,
            challenge: "chal_1",
            methods: ["totp", "recovery"],
            name: "Ada",
          });
        },
        "POST /api/v1/auth/sign-in/second-step": async (r) => {
          sent.second = await r.json();
          signedIn = true;
          return json({ signedIn: true });
        },
      }),
    );
    expect(await screen.findByRole("heading", { name: "Sign in" })).toBeInTheDocument();
    expect(await screen.findByRole("link", { name: "Sign in with Acme SSO" })).toHaveAttribute(
      "href",
      "/api/v1/auth/providers/signprov_1/start",
    );
    await userEvent.type(screen.getByLabelText("Username"), "ada");
    await userEvent.type(screen.getByLabelText("Password"), "correct horse battery");
    await userEvent.click(screen.getByRole("button", { name: "Sign in" }));

    expect(await screen.findByRole("heading", { name: "One more step" })).toBeInTheDocument();
    expect(screen.getByText("Hello, Ada.")).toBeInTheDocument();
    await userEvent.type(screen.getByLabelText("Code"), "123 456");
    await userEvent.click(screen.getByRole("checkbox", { name: /Trust this browser/ }));
    await userEvent.click(screen.getByRole("button", { name: "Continue" }));

    expect(await screen.findByRole("navigation", { name: "Main" })).toBeInTheDocument();
    expect(sent.first).toEqual({
      username: "ada",
      password: "correct horse battery",
      remember: false,
    });
    expect(sent.second).toEqual({
      challenge: "chal_1",
      method: "totp",
      code: "123456",
      trust: true,
    });
  });

  it("says what went wrong, and offers the other second steps", async () => {
    renderApp(
      fakeApi({
        ...shell,
        "GET /api/v1/session": () => problem(401, "core.unauthenticated"),
        "GET /api/v1/auth/options": () =>
          json({ setupRequired: false, passkeys: false, providers: [] }),
        "POST /api/v1/auth/sign-in": () =>
          json({ signedIn: false, challenge: "chal_1", methods: ["totp", "recovery"] }),
        "POST /api/v1/auth/sign-in/second-step": () =>
          problem(401, "auth.bad_code", "That code isn't right, or it was used already."),
      }),
    );
    await userEvent.type(await screen.findByLabelText("Username"), "ada");
    await userEvent.type(screen.getByLabelText("Password"), "correct horse battery");
    await userEvent.click(screen.getByRole("button", { name: "Sign in" }));
    await userEvent.click(await screen.findByRole("button", { name: "A recovery code" }));
    await userEvent.type(screen.getByLabelText("Recovery code"), "abcde-fghij");
    await userEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "That code isn't right, or it was used already.",
    );
  });

  it("makes the first admin with the setup code", async () => {
    let made = false;
    let body: unknown;
    renderApp(
      fakeApi({
        ...shell,
        "GET /api/v1/session": () => (made ? json(ada) : problem(401, "core.unauthenticated")),
        "GET /api/v1/auth/options": () =>
          json({ setupRequired: true, passkeys: false, providers: [] }),
        "POST /api/v1/auth/setup": async (r) => {
          body = await r.json();
          made = true;
          return json({ signedIn: true });
        },
      }),
    );
    expect(await screen.findByRole("heading", { name: "Welcome to Racksail" })).toBeInTheDocument();
    await userEvent.type(await screen.findByLabelText("Setup code"), " 1234-5678 ");
    await userEvent.type(screen.getByLabelText("Username"), "ada");
    await userEvent.type(screen.getByLabelText("New password"), "correct horse battery");
    await userEvent.click(screen.getByRole("button", { name: "Make the admin and sign in" }));
    expect(await screen.findByRole("navigation", { name: "Main" })).toBeInTheDocument();
    expect(body).toEqual({ code: "1234-5678", username: "ada", password: "correct horse battery" });
  });

  it("checks the first admin's fields in the panel's words, not the browser's", async () => {
    let asked = false;
    renderApp(
      fakeApi({
        ...shell,
        "GET /api/v1/session": () => problem(401, "core.unauthenticated"),
        "GET /api/v1/auth/options": () =>
          json({ setupRequired: true, passkeys: false, providers: [] }),
        "POST /api/v1/auth/setup": () => {
          asked = true;
          return json({ signedIn: true });
        },
      }),
    );
    const code = await screen.findByLabelText("Setup code");
    await userEvent.type(screen.getByLabelText("Email address"), "ada");
    await userEvent.click(screen.getByRole("button", { name: "Make the admin and sign in" }));
    // The setup code, the username, the email and the password.
    expect(await screen.findByText("4 fields need attention.")).toBeInTheDocument();
    expect(screen.getAllByText("Fill in this field.")).toHaveLength(3);
    expect(
      screen.getByText("Enter an email address, such as name@example.com."),
    ).toBeInTheDocument();
    expect(code).toHaveFocus();
    expect(code).toHaveAccessibleDescription(/Fill in this field\./);
    expect(asked).toBe(false);
  });

  it("offers the server's certificate where the browser may warn", async () => {
    const user = userEvent.setup();
    const messages = { ...shellMessages, ...identityEnglish };
    const at = (hostname: string) => <Warned location={{ protocol: "https:", hostname }} />;
    let outside = false;
    let asked = 0;
    const api = fakeApi({
      "GET /api/v1/auth/options": () => {
        asked++;
        return json({ setupRequired: false, passkeys: false, outside, providers: [] });
      },
    });
    const named = renderWithProviders(at("panel.example.com"), { messages, api });
    expect(screen.queryByRole("button")).toBeNull();
    expect(asked).toBe(0);
    named.unmount();
    // Someone on the internet only gets the file once they have signed in.
    outside = true;
    const away = renderWithProviders(at("192.168.1.20"), { messages, api });
    await expect(screen.findByRole("button", {}, { timeout: 200 })).rejects.toThrow();
    expect(asked).toBe(1);
    away.unmount();
    outside = false;
    renderWithProviders(at("192.168.1.20"), { messages, api });
    await user.click(
      await screen.findByRole("button", { name: "Does your browser warn about this page?" }),
    );
    const dialog = await screen.findByRole("dialog", { name: "Open the panel without a warning" });
    expect(within(dialog).getByRole("link", { name: "Download the certificate" })).toHaveAttribute(
      "href",
      "/api/v1/edge/authority/file",
    );
    expect(within(dialog).getAllByRole("listitem").length).toBeGreaterThan(1);
    await user.click(within(dialog).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("chooses a password with a sign-in link", async () => {
    window.history.replaceState(null, "", "/activate#rsi_code");
    let used = false;
    let body: unknown;
    renderApp(
      fakeApi({
        ...shell,
        "GET /api/v1/session": () => (used ? json(ada) : problem(401, "core.unauthenticated")),
        "POST /api/v1/auth/links/lookup": () =>
          json({ username: "ada", purpose: "activate", expiresAt: "2030-01-01T10:00:00Z" }),
        "POST /api/v1/auth/links/use": async (r) => {
          body = await r.json();
          used = true;
          return json({ signedIn: true });
        },
      }),
      "/activate",
    );
    expect(
      await screen.findByRole("heading", { name: "Choose your password" }),
    ).toBeInTheDocument();
    await userEvent.type(await screen.findByLabelText("New password"), "correct horse battery");
    await userEvent.type(screen.getByLabelText("New password again"), "correct horse batterz");
    expect(screen.getByText("The two passwords aren't the same.")).toBeInTheDocument();
    // Sent like that, it says what needs attention and goes there instead.
    await userEvent.click(screen.getByRole("button", { name: "Save the password and sign in" }));
    expect(screen.getByText("One field needs attention.")).toBeInTheDocument();
    expect(screen.getByLabelText("New password again")).toHaveFocus();
    expect(body).toBeUndefined();
    await userEvent.clear(screen.getByLabelText("New password again"));
    await userEvent.type(screen.getByLabelText("New password again"), "correct horse battery");
    await userEvent.click(screen.getByRole("button", { name: "Save the password and sign in" }));
    await waitFor(() =>
      expect(body).toEqual({ code: "rsi_code", password: "correct horse battery" }),
    );
    await waitFor(() => expect(window.location.pathname).toBe("/"));
  });

  it("reads what the address brings", () => {
    expect(readArrival({ pathname: "/activate", hash: "#rsi_abc" })).toEqual({
      kind: "activate",
      code: "rsi_abc",
    });
    expect(
      readArrival({ pathname: "/sign-in", hash: "#challenge=c1&methods=totp,passkey" }),
    ).toEqual({
      kind: "second-step",
      challenge: "c1",
      methods: ["totp", "passkey"],
    });
    expect(readArrival({ pathname: "/sign-in", hash: "#error=auth.identity_unlinked" })).toEqual({
      kind: "error",
      code: "auth.identity_unlinked",
    });
    expect(readArrival({ pathname: "/sites", hash: "" })).toEqual({ kind: "sign-in" });
  });

  it("asks someone who must first set up a second step to do it", async () => {
    renderApp(
      fakeApi({
        ...shell,
        "GET /api/v1/session": () => json({ ...ada, pending: "two-factor" }),
        "GET /api/v1/me/mfa": () => json({ methods: [] }),
      }),
    );
    expect(
      await screen.findByRole("heading", { name: "Add a second sign-in step" }),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Authenticator app/ })).toBeInTheDocument();
    expect(screen.queryByRole("navigation", { name: "Main" })).not.toBeInTheDocument();
  });

  it("asks someone setting up a second step first to confirm it's them, the way they sign in", async () => {
    renderApp(
      fakeApi({
        ...shell,
        "GET /api/v1/session": () =>
          json({
            ...ada,
            pending: "two-factor",
            stepUpMethods: ["redirect:signprov_2"],
            stepUpTitles: { "redirect:signprov_2": "Acme SSO" },
          }),
        "GET /api/v1/me/mfa": () => json({ methods: [] }),
        "POST /api/v1/me/totp": () => problem(403, "auth.step_up_required"),
      }),
    );
    await userEvent.click(await screen.findByRole("button", { name: /Authenticator app/ }));
    const dialog = await screen.findByRole("dialog", { name: "Confirm it's you" });
    expect(
      within(dialog).getByRole("button", { name: "Continue at Acme SSO" }),
    ).toBeInTheDocument();
    expect(within(dialog).queryByLabelText(/Password/)).not.toBeInTheDocument();
  });
});

function Guarded() {
  const api = useApi();
  const { guard } = useStepUp();
  const [result, setResult] = useState("");
  return (
    <>
      <button
        type="button"
        onClick={() =>
          guard(async () => {
            const { response } = await api.POST("/api/v1/me/tokens", { body: { name: "ci" } });
            if (!response.ok) {
              throw new ApiError(response.status, {
                type: "about:blank",
                status: response.status,
                code: "auth.step_up_required",
              });
            }
            return "made";
          }).then(setResult, () => setResult("refused"))
        }
      >
        Make
      </button>
      <output>{result}</output>
    </>
  );
}

describe("confirming it's you", () => {
  it("asks before a sensitive action and runs it again once confirmed", async () => {
    let confirmed = false;
    let password = "";
    const api = fakeApi({
      "POST /api/v1/me/tokens": () =>
        confirmed ? json({ id: "tok_1" }, 201) : problem(403, "auth.step_up_required"),
      "POST /api/v1/session/step-up": async (r) => {
        password = ((await r.json()) as { password: string }).password;
        confirmed = true;
        return json({ steppedUpUntil: "2030-01-01T10:00:00Z" });
      },
    });
    renderWithProviders(
      <SessionProvider value={{ session: ada, refresh: async () => {} }}>
        <StepUpProvider>
          <Guarded />
        </StepUpProvider>
      </SessionProvider>,
      { api },
    );
    await userEvent.click(screen.getByRole("button", { name: "Make" }));
    const dialog = await screen.findByRole("dialog", { name: "Confirm it's you" });
    await userEvent.type(
      within(dialog).getByLabelText("Password", { selector: "input" }),
      "my password",
    );
    await userEvent.click(within(dialog).getByRole("button", { name: "Check and continue" }));
    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("made"));
    expect(password).toBe("my password");
  });

  it("previews a new email address, and asks before saving it", async () => {
    let confirmed = false;
    const previewed: unknown[] = [];
    const saved: unknown[] = [];
    const me = {
      id: "user_1",
      username: "ada",
      name: "Ada Lovelace",
      email: "ada@example.com",
      home: { level: "server" },
      grants: [{ role: "admin", scope: { level: "server" } }],
      allowFrom: [],
      passwordSet: true,
      twoFactor: false,
      createdAt: "2026-10-01T10:00:00Z",
      updatedAt: "2026-10-15T10:00:00Z",
      revision: 3,
      security: {
        totp: false,
        passkeys: 0,
        recoveryCodes: 0,
        methods: [],
        devices: 0,
        links: [],
        required: false,
      },
    };
    const api = fakeApi({
      ...shell,
      "GET /api/v1/session": () => json(ada),
      "GET /api/v1/me": () => json(me),
      "PUT /api/v1/me": async (r) => {
        const dryRun = new URL(r.url).searchParams.get("dryRun") === "true";
        // A preview never asks to confirm it's you; applying a new address does.
        if (!dryRun && !confirmed) {
          return problem(403, "auth.step_up_required");
        }
        (dryRun ? previewed : saved).push(await r.json());
        return json(
          {
            id: dryRun ? "chg_preview" : "chg_1",
            title: "Change your profile",
            state: dryRun ? "planned" : "applying",
            dryRun,
            risk: "low",
            createdAt: "2026-10-15T10:00:00Z",
            estimate: { downloadBytes: 0, diskBytes: 0, memoryBytes: 0 },
            changes: [
              {
                op: "action",
                kind: "core.user",
                id: "user_1",
                action: "update_profile",
                scope: { level: "server" },
                diff: [
                  {
                    path: "email",
                    op: "replace",
                    before: "ada@example.com",
                    after: "ada@example.org",
                  },
                ],
                source: { type: "request" },
              },
            ],
            effects: [],
          },
          dryRun ? 200 : 202,
        );
      },
      "POST /api/v1/session/step-up": () => {
        confirmed = true;
        return json({ steppedUpUntil: "2030-01-01T10:00:00Z" });
      },
    });
    renderApp(api, "/settings/profile");
    const address = await screen.findByLabelText("Email address");
    await userEvent.clear(address);
    await userEvent.type(address, "ada@example.org");
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    // The preview is the change set of a dry run; nothing is saved yet.
    const preview = await screen.findByRole("dialog", { name: "Change your details" });
    expect(await within(preview).findByText("ada@example.org")).toBeInTheDocument();
    const profile = { name: "Ada Lovelace", email: "ada@example.org", locale: "" };
    expect(previewed).toEqual([profile]);
    expect(saved).toEqual([]);
    await userEvent.click(within(preview).getByRole("button", { name: "Apply" }));
    const dialog = await screen.findByRole("dialog", { name: "Confirm it's you" });
    await userEvent.type(
      within(dialog).getByLabelText("Password", { selector: "input" }),
      "my password",
    );
    await userEvent.click(within(dialog).getByRole("button", { name: "Check and continue" }));
    await waitFor(() => expect(saved).toEqual([profile]));
    expect(await screen.findByText("Your details are saved.")).toBeInTheDocument();
    expect(screen.queryByRole("dialog", { name: "Change your details" })).not.toBeInTheDocument();
  });

  it("gives up when the person doesn't confirm", async () => {
    const api = fakeApi({ "POST /api/v1/me/tokens": () => problem(403, "auth.step_up_required") });
    renderWithProviders(
      <SessionProvider value={{ session: ada, refresh: async () => {} }}>
        <StepUpProvider>
          <Guarded />
        </StepUpProvider>
      </SessionProvider>,
      { api },
    );
    await userEvent.click(screen.getByRole("button", { name: "Make" }));
    const dialog = await screen.findByRole("dialog", { name: "Confirm it's you" });
    await userEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("refused"));
  });

  // Someone who signs in through an outside provider has no password here.
  const carol = (methods: string[], titles: Record<string, string>): PanelSession => ({
    ...ada,
    stepUpMethods: methods,
    stepUpTitles: titles,
  });
  const guarded = (session: PanelSession, api: ReturnType<typeof fakeApi>) =>
    renderWithProviders(
      <SessionProvider value={{ session, refresh: async () => {} }}>
        <StepUpProvider>
          <Guarded />
        </StepUpProvider>
      </SessionProvider>,
      { api },
    );

  it("tells someone who signs in at a directory that a password here takes its place", async () => {
    const me = {
      id: "user_1",
      username: "carol",
      name: "Carol",
      home: { level: "server" },
      grants: [{ role: "readonly", scope: { level: "server" } }],
      allowFrom: [],
      passwordSet: false,
      twoFactor: false,
      createdAt: "2026-10-01T10:00:00Z",
      updatedAt: "2026-10-15T10:00:00Z",
      revision: 1,
    };
    const profile = (session: PanelSession) =>
      renderApp(
        fakeApi({
          ...shell,
          "GET /api/v1/session": () => json(session),
          "GET /api/v1/me": () => json(me),
        }),
        "/settings/profile",
      );
    const { unmount } = profile(
      carol(["directory:signprov_1", "directory:signprov_4"], {
        "directory:signprov_1": "Company directory",
        "directory:signprov_4": "Lab directory",
      }),
    );
    expect(
      await screen.findByText(
        "You sign in with your password at Company directory or Lab directory, which also confirms it's you. " +
          "A password added here takes its place on this panel's sign-in screen, " +
          "and keeps working even once Company directory or Lab directory no longer lets you in.",
      ),
    ).toBeInTheDocument();
    unmount();

    profile(carol(["redirect:signprov_2"], { "redirect:signprov_2": "Acme SSO" }));
    expect(
      await screen.findByText(
        "You sign in without a password of your own now. Add one to sign in with it too; it asks you to confirm it's you first.",
      ),
    ).toBeInTheDocument();
  });

  it("asks for the password of the directory someone signs in with, not one here", async () => {
    let confirmed = false;
    let sent: unknown = null;
    guarded(
      carol(["directory:signprov_1"], { "directory:signprov_1": "Company directory" }),
      fakeApi({
        "POST /api/v1/me/tokens": () =>
          confirmed ? json({ id: "tok_1" }, 201) : problem(403, "auth.step_up_required"),
        "POST /api/v1/session/step-up": async (r) => {
          sent = await r.json();
          confirmed = true;
          return json({ steppedUpUntil: "2030-01-01T10:00:00Z" });
        },
      }),
    );
    await userEvent.click(screen.getByRole("button", { name: "Make" }));
    const dialog = await screen.findByRole("dialog", { name: "Confirm it's you" });
    expect(within(dialog).queryByRole("tab")).not.toBeInTheDocument();
    await userEvent.type(
      within(dialog).getByLabelText("Your password at Company directory"),
      "directory secret",
    );
    await userEvent.click(within(dialog).getByRole("button", { name: "Check and continue" }));
    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("made"));
    expect(sent).toEqual({ password: "directory secret", provider: "signprov_1" });
  });

  it("sends someone to the provider's page they sign in on, to come back here", async () => {
    const load = vi.spyOn(page, "load").mockImplementation(() => {});
    window.history.replaceState(null, "", "/settings/tokens?new=1");
    let back = "";
    guarded(
      carol(["redirect:signprov_2"], { "redirect:signprov_2": "Acme SSO" }),
      fakeApi({
        "POST /api/v1/me/tokens": () => problem(403, "auth.step_up_required"),
        "POST /api/v1/session/step-up/providers/signprov_2/start": (r) => {
          back = new URL(r.url).searchParams.get("back") ?? "";
          return json({ location: "https://idp.example/authorize?state=1" });
        },
      }),
    );
    await userEvent.click(screen.getByRole("button", { name: "Make" }));
    const dialog = await screen.findByRole("dialog", { name: "Confirm it's you" });
    expect(within(dialog).queryByLabelText(/Password/)).not.toBeInTheDocument();
    expect(within(dialog).getByText(/You sign in at Acme SSO again/)).toBeInTheDocument();
    await userEvent.click(within(dialog).getByRole("button", { name: "Continue at Acme SSO" }));
    await waitFor(() => expect(load).toHaveBeenCalledWith("https://idp.example/authorize?state=1"));
    expect(back).toBe("/settings/tokens?new=1");
  });

  it("says what went wrong at the provider's page, back from it", async () => {
    window.history.replaceState(
      null,
      "",
      "/settings/tokens#step-up-error=auth.someone_else&provider=signprov_2",
    );
    guarded(carol(["redirect:signprov_2"], { "redirect:signprov_2": "Acme SSO" }), fakeApi());
    const dialog = await screen.findByRole("dialog", { name: "Confirm it's you" });
    expect(
      within(dialog).getByText("Confirming it's you at Acme SSO didn't work. Try again."),
    ).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Continue at Acme SSO" })).toBeEnabled();
    expect(window.location.hash).toBe("");
    expect(window.location.pathname).toBe("/settings/tokens");
  });

  it("asks a second step from an add-on, which may ask for an answer", async () => {
    let confirmed = false;
    let sent: unknown = null;
    guarded(
      carol(["mfa:signprov_3"], { "mfa:signprov_3": "Text message" }),
      fakeApi({
        "POST /api/v1/me/tokens": () =>
          confirmed ? json({ id: "tok_1" }, 201) : problem(403, "auth.step_up_required"),
        "POST /api/v1/session/step-up/mfa/signprov_3": () =>
          json({ ceremony: "cer_1", prompt: "Type the code we texted you.", input: true }),
        "POST /api/v1/session/step-up": async (r) => {
          sent = await r.json();
          confirmed = true;
          return json({ steppedUpUntil: "2030-01-01T10:00:00Z" });
        },
      }),
    );
    await userEvent.click(screen.getByRole("button", { name: "Make" }));
    const dialog = await screen.findByRole("dialog", { name: "Confirm it's you" });
    expect(await within(dialog).findByText("Type the code we texted you.")).toBeInTheDocument();
    await userEvent.type(within(dialog).getByLabelText("Answer"), "424242");
    await userEvent.click(within(dialog).getByRole("button", { name: "Check and continue" }));
    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("made"));
    expect(sent).toEqual({ ceremony: "cer_1", code: "424242" });
  });

  it("says when nothing can check it's the person, rather than ask for a password", async () => {
    guarded(
      carol([], {}),
      fakeApi({ "POST /api/v1/me/tokens": () => problem(403, "auth.step_up_required") }),
    );
    await userEvent.click(screen.getByRole("button", { name: "Make" }));
    const dialog = await screen.findByRole("dialog", { name: "Confirm it's you" });
    expect(within(dialog).getByText(/The panel has no way to check it's you/)).toBeInTheDocument();
    expect(within(dialog).queryByLabelText(/Password/)).not.toBeInTheDocument();
    expect(
      within(dialog).queryByRole("button", { name: "Check and continue" }),
    ).not.toBeInTheDocument();
  });

  it("reads what the browser came back with from a provider's page", () => {
    expect(readStepUpReturn("#stepped-up=1")).toEqual({ steppedUp: true });
    expect(readStepUpReturn("#step-up-error=auth.someone_else&provider=signprov_2")).toEqual({
      steppedUp: false,
      error: "auth.someone_else",
      provider: "signprov_2",
    });
    expect(readStepUpReturn("#linked=signprov_2")).toEqual({ steppedUp: false });
  });
});

describe("sign-in providers", () => {
  it("say when nothing provides what they name any more", async () => {
    const provider = (id: string, title: string, name: string, status: unknown) => ({
      id,
      kind: "core.signin_provider",
      scope: { level: "server" },
      revision: 1,
      generation: 1,
      createdAt: "2026-10-01T10:00:00Z",
      updatedAt: "2026-10-15T10:00:00Z",
      spec: { capability: "identity", provider: name, title },
      status,
    });
    const api = fakeApi({
      ...shell,
      "GET /api/v1/session": () => json(ada),
      "GET /api/v1/core/signin-policies": () => json({ items: [], next: "" }),
      "GET /api/v1/core/signin-providers": () =>
        json({
          items: [
            provider("signprov_1", "Company directory", "ldap-sign-in", {
              phase: "degraded",
              code: "auth.provider_missing",
              message:
                "Nothing on this panel provides ldap-sign-in. Install the add-on that does, or check the name.",
            }),
            provider("signprov_2", "Single sign-on", "oidc-sign-in", { phase: "ready" }),
          ],
          next: "",
        }),
    });
    renderApp(api, "/settings/sign-in");
    const list = await screen.findByRole("list", { name: "Sign-in providers" });
    const items = within(list).getAllByRole("listitem");
    expect(items[0]).toHaveTextContent("Not available");
    expect(items[0]).toHaveTextContent(
      "Nothing on this panel provides ldap-sign-in. Install the add-on that does, or check the name.",
    );
    expect(items[1]).not.toHaveTextContent("Not available");
    expect(items[1]).toHaveTextContent("oidc-sign-in");
  });
});

describe("the sign-in providers' editor", () => {
  it("names every field of the kind as the panel describes it from the catalogs", async () => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });
    const api = fakeApi({
      ...shell,
      "GET /api/v1/session": () => json(ada),
      "GET /api/v1/core/signin-policies": () => json({ items: [], next: "" }),
      "GET /api/v1/core/signin-providers": () => json({ items: [], next: "" }),
      "GET /api/v1/kinds/core.signin_provider": () =>
        json(kinds.find((kind) => kind.name === "core.signin_provider")),
    });
    renderApp(api, "/settings/sign-in", { locale: "en-XA" });
    const add = await screen.findByRole("button", {
      name: pseudoMessage(identityEnglish["identity.providerAdd"], "en-XA"),
    });
    await user.click(add);
    const dialog = await screen.findByRole("dialog");
    // Everything the form folds away, and a grant of the users it adds.
    const advanced = await within(dialog).findByRole("button", {
      name: pseudoMessage("Advanced", "en-XA"),
    });
    await user.click(advanced);
    const grants = pseudoMessage("What new users may do", "en-XA");
    const grant = await within(dialog).findByRole("button", {
      name: (name) => name.includes(grants),
    });
    await user.click(grant);
    await within(dialog).findAllByRole("combobox");
    expect(untranslatedText(dialog)).toEqual([]);
  });
});

describe("API tokens", () => {
  it("makes a token and shows it once", async () => {
    let made: unknown;
    const tokens: unknown[] = [];
    const api = fakeApi({
      ...shell,
      "GET /api/v1/session": () => json(ada),
      "GET /api/v1/me/tokens": () => json({ tokens }),
      "GET /api/v1/core/accounts": () => json({ items: [], next: "" }),
      "POST /api/v1/me/tokens": async (r) => {
        made = await r.json();
        const token = {
          id: "tok_1",
          user: "user_1",
          name: "Deploys",
          hint: "rsk_abcd",
          permissions: ["*.read"],
          accounts: null,
          allowFrom: null,
          createdAt: "2026-10-15T10:00:00Z",
        };
        tokens.push(token);
        return json({ ...token, token: "rsk_abcdsecret" }, 201);
      },
    });
    renderApp(api, "/settings/tokens");
    expect(await screen.findByText("No API tokens yet")).toBeInTheDocument();
    await userEvent.click(
      screen.getAllByRole("button", { name: "Make a token" })[0] as HTMLElement,
    );
    const dialog = await screen.findByRole("dialog", { name: "Make an API token" });
    await userEvent.type(within(dialog).getByLabelText("Name"), "Deploys");
    await userEvent.click(within(dialog).getByRole("radio", { name: "Only look" }));
    await userEvent.click(within(dialog).getByRole("button", { name: "Make a token" }));
    const shown = await screen.findByRole("dialog", { name: "Your token Deploys" });
    expect(within(shown).getByDisplayValue("rsk_abcdsecret")).toBeInTheDocument();
    expect(made).toMatchObject({ name: "Deploys", permissions: ["*.read"] });
    expect((made as { expiresAt: string }).expiresAt).toMatch(/^\d{4}-/);
    await userEvent.click(within(shown).getByRole("button", { name: "I've kept it" }));
    expect(await screen.findByText("Deploys")).toBeInTheDocument();
    expect(screen.queryByDisplayValue("rsk_abcdsecret")).not.toBeInTheDocument();
  });
});

describe("viewing the panel as someone", () => {
  it("shows the banner the whole time and stops on request", async () => {
    const load = vi.spyOn(page, "load").mockImplementation(() => {});
    let stopped = false;
    const api = fakeApi({
      "DELETE /api/v1/session/impersonation": () => {
        stopped = true;
        return new Response(null, { status: 204 });
      },
    });
    const viewed: PanelSession = {
      ...ada,
      user: { id: "user_2", name: "Bea" },
      impersonation: {
        by: "user_1",
        name: "Ada",
        startedAt: "2026-10-15T10:00:00Z",
        endsAt: "2026-10-15T11:00:00Z",
      },
    };
    renderWithProviders(
      <SessionProvider value={{ session: viewed, refresh: async () => {} }}>
        <ImpersonationBanner />
      </SessionProvider>,
      { api },
    );
    const banner = screen.getByRole("region", { name: "Viewing the panel as someone else" });
    expect(banner).toHaveTextContent("Ada, you're viewing the panel as Bea");
    // The button takes the banner's protected colors, not the theme's.
    const stop = within(banner).getByRole("button", { name: "Stop viewing as Bea" });
    expect(stop.className).toMatch(/\bbg-critical-warning-foreground\b/);
    expect(stop.className).toMatch(/\btext-critical-warning\b/);
    expect(stop.className).not.toMatch(
      /\b(bg-card|border-input|hover:bg-accent|hover:text-accent-foreground)\b/,
    );
    await userEvent.click(stop);
    await waitFor(() => expect(load).toHaveBeenCalledWith("/"));
    expect(stopped).toBe(true);
  });

  it("shows the person's sessions without a way to sign them out", async () => {
    const session = (id: string, device: string, current: boolean) => ({
      id,
      current,
      device,
      method: "password",
      ip: "198.51.100.7",
      createdAt: "2026-10-15T09:00:00Z",
      lastSeenAt: "2026-10-15T10:00:00Z",
      expiresAt: "2026-10-15T21:00:00Z",
    });
    const viewed: PanelSession = {
      ...ada,
      user: { id: "user_2", name: "Bea" },
      impersonation: {
        by: "user_1",
        name: "Ada",
        startedAt: "2026-10-15T10:00:00Z",
        endsAt: "2026-10-15T11:00:00Z",
      },
    };
    const api = fakeApi({
      ...shell,
      "GET /api/v1/session": () => json(viewed),
      "GET /api/v1/me/sessions": () =>
        json({
          sessions: [
            session("ses_1", "Firefox on Linux", true),
            session("ses_2", "Safari on iPhone", false),
          ],
        }),
    });
    renderApp(api, "/settings/sessions");
    expect(await screen.findByText("Safari on iPhone")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Sign out" })).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Sign out everywhere else" }),
    ).not.toBeInTheDocument();
    expect(screen.getByText(/how they sign in can only be looked at/)).toBeInTheDocument();
  });

  const viewed: PanelSession = {
    ...ada,
    user: { id: "user_2", name: "Bea", username: "bea" },
    impersonation: {
      by: "user_1",
      name: "Ada",
      startedAt: "2026-10-15T10:00:00Z",
      endsAt: "2026-10-15T11:00:00Z",
    },
  };
  const bea = {
    id: "user_2",
    username: "bea",
    name: "Bea",
    email: "bea@example.com",
    home: { level: "account", id: "acct_1" },
    grants: [{ role: "owner", scope: { level: "account", id: "acct_1" } }],
    allowFrom: [],
    passwordSet: true,
    twoFactor: true,
    createdAt: "2026-10-01T10:00:00Z",
    updatedAt: "2026-10-15T10:00:00Z",
    revision: 3,
    security: {
      totp: true,
      passkeys: 1,
      recoveryCodes: 8,
      methods: ["signprov_1"],
      devices: 2,
      links: ["signprov_2"],
      alertChannel: "ntfy",
      required: false,
    },
  };
  const absent = (...names: string[]) => {
    for (const name of names) {
      expect(screen.queryByRole("button", { name })).not.toBeInTheDocument();
    }
  };

  it("shows how the person signs in without a way to change it", async () => {
    const api = fakeApi({
      ...shell,
      "GET /api/v1/session": () => json(viewed),
      "GET /api/v1/me": () => json(bea),
      "GET /api/v1/me/passkeys": () =>
        json({
          passkeys: [
            {
              id: "passkey_1",
              name: "Bea's phone",
              synced: true,
              createdAt: "2026-10-02T10:00:00Z",
            },
          ],
        }),
      "GET /api/v1/me/mfa": () =>
        json({ methods: [{ id: "signprov_1", title: "Push approval", enabled: true }] }),
      "GET /api/v1/me/links": () =>
        json({
          links: [
            {
              provider: "signprov_2",
              title: "Company directory",
              username: "bea",
              linkedAt: "2026-10-03T10:00:00Z",
            },
          ],
        }),
      "GET /api/v1/auth/options": () =>
        json({
          passkeys: true,
          setupRequired: false,
          providers: [
            { id: "signprov_2", title: "Company directory", method: "password" },
            { id: "signprov_3", title: "Keycloak", method: "redirect" },
          ],
        }),
      "GET /api/v1/me/devices": () =>
        json({
          devices: [1, 2].map((n) => ({
            id: `device_${n}`,
            name: n === 1 ? "Firefox on Linux" : "Safari on iPhone",
            current: n === 1,
            createdAt: "2026-10-04T10:00:00Z",
            lastUsedAt: "2026-10-15T10:00:00Z",
            expiresAt: "2026-11-04T10:00:00Z",
          })),
        }),
      "GET /api/v1/me/alerts": () =>
        json({
          channel: "ntfy",
          types: [{ id: "ntfy", title: "ntfy", settings: { type: "object" } }],
        }),
    });
    renderApp(api, "/settings/security");
    expect(await screen.findByText("Safari on iPhone")).toBeInTheDocument();
    expect(await screen.findByText("Bea's phone")).toBeInTheDocument();
    expect(await screen.findByText("Company directory")).toBeInTheDocument();
    expect(await screen.findByText("Push approval")).toBeInTheDocument();
    expect(screen.getByText(/how they sign in can only be looked at/)).toBeInTheDocument();
    absent(
      "Set up",
      "Remove",
      "Add a passkey",
      "Rename Bea's phone",
      "Remove Bea's phone",
      "Make new codes",
      "Turn off",
      "Stop signing in with it",
      "Link",
      "Stop trusting",
      "Stop trusting all",
      "Change its settings",
    );
    // Nothing is offered to link, and where alerts go shows without
    // changing.
    expect(screen.queryByText("Keycloak")).not.toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "Send them to" })).toBeDisabled();
  });

  it("shows the person's tokens and keys without a way to change them", async () => {
    const api = fakeApi({
      ...shell,
      "GET /api/v1/session": () => json(viewed),
      "GET /api/v1/me/tokens": () =>
        json({
          tokens: [
            {
              id: "tok_1",
              user: "user_2",
              name: "Deploys",
              hint: "rsk_abcd",
              permissions: ["*.read"],
              accounts: null,
              allowFrom: null,
              createdAt: "2026-10-15T10:00:00Z",
            },
          ],
        }),
      "GET /api/v1/me/ssh-keys": () =>
        json({
          keys: [
            {
              id: "sshkey_1",
              name: "Laptop",
              type: "ssh-ed25519",
              fingerprint: "SHA256:abc",
              publicKey: "ssh-ed25519 AAAA laptop",
            },
          ],
        }),
    });
    const { unmount } = renderApp(api, "/settings/tokens");
    expect(await screen.findByText("Deploys")).toBeInTheDocument();
    expect(screen.getByText(/how they sign in can only be looked at/)).toBeInTheDocument();
    absent("Make a token", "Revoke");
    unmount();
    renderApp(api, "/settings/ssh-keys");
    expect(await screen.findByText("Laptop")).toBeInTheDocument();
    absent("Add a key", "Remove");
  });

  it("changes the person's name but not their address or password", async () => {
    const api = fakeApi({
      ...shell,
      "GET /api/v1/session": () => json(viewed),
      "GET /api/v1/me": () => json(bea),
    });
    renderApp(api, "/settings/profile");
    const address = await screen.findByLabelText("Email address");
    expect(address).toHaveAttribute("readonly");
    expect(screen.getByLabelText("Name")).not.toHaveAttribute("readonly");
    expect(screen.getByText(/how they sign in can only be looked at/)).toBeInTheDocument();
    absent("Change the password");
    expect(screen.queryByLabelText("New password")).not.toBeInTheDocument();
  });
});

describe("your password", () => {
  it("is added, and the fields it empties then need no attention", async () => {
    let passwordSet = false;
    const sent: unknown[] = [];
    const me = () => ({
      id: "user_1",
      username: "ada",
      name: "Ada Lovelace",
      email: "ada@example.com",
      home: { level: "server" },
      grants: [{ role: "admin", scope: { level: "server" } }],
      allowFrom: [],
      passwordSet,
      twoFactor: false,
      createdAt: "2026-10-01T10:00:00Z",
      updatedAt: "2026-10-15T10:00:00Z",
      revision: 3,
    });
    renderApp(
      fakeApi({
        ...shell,
        "GET /api/v1/session": () => json(ada),
        "GET /api/v1/me": () => json(me()),
        "PUT /api/v1/me/password": async (r) => {
          sent.push(await r.json());
          passwordSet = true;
          return new Response(null, { status: 204 });
        },
      }),
      "/settings/profile",
    );
    const user = userEvent.setup();
    expect(await screen.findByRole("heading", { name: "Add a password" })).toBeInTheDocument();
    await user.type(screen.getByLabelText("New password"), "correct horse battery");
    await user.type(screen.getByLabelText("New password again"), "correct horse battery");
    await user.click(screen.getByRole("button", { name: "Add the password" }));
    await waitFor(() => expect(sent).toHaveLength(1));

    // Now it asks for the current password too, and every field is empty.
    expect(await screen.findByLabelText("Current password")).toHaveValue("");
    expect(await screen.findByText("Your password is changed.")).toBeInTheDocument();
    expect(screen.queryByText(/need attention/)).not.toBeInTheDocument();
    expect(screen.getByLabelText("New password")).not.toHaveAttribute("aria-invalid");
    expect(sent).toEqual([{ new: "correct horse battery", endOtherSessions: true }]);
  });
});

describe("the command bar", () => {
  const signedIn = (session: PanelSession, routes: Parameters<typeof fakeApi>[0] = {}) =>
    fakeApi({
      ...shell,
      "GET /api/v1/session": () => json(session),
      "GET /api/v1/core/users": () => json({ items: [], next: "" }),
      "GET /api/v1/core/accounts": () => json({ items: [], next: "" }),
      "GET /api/v1/me/tokens": () => json({ tokens: [] }),
      ...routes,
    });

  it("reaches people and access and the person's own screens", async () => {
    // It types a lot, so keys go in without waiting between them, which a
    // busy machine would stretch past the test's time.
    const user = userEvent.setup({ delay: null });
    renderApp(signedIn(ada));
    await screen.findByRole("navigation", { name: "Main" });
    await user.keyboard("{Control>}k{/Control}");
    const bar = await screen.findByRole("dialog", { name: "Command bar" });
    const input = within(bar).getByRole("combobox");
    for (const [typed, names] of [
      ["user", ["Users", "Add a user"]],
      ["audit", ["Audit log"]],
      ["token", ["API tokens", "Make an API token"]],
      ["secur", ["Security"]],
      ["sign", ["Sign-in settings", "Sign out"]],
      ["role", ["Roles and permissions"]],
      ["account", ["Accounts", "Open an account"]],
      ["ssh", ["SSH keys", "Add an SSH key"]],
      ["session", ["Where you're signed in"]],
    ] as const) {
      await user.clear(input);
      await user.type(input, typed);
      for (const name of names) {
        expect(within(bar).getByRole("option", { name })).toBeInTheDocument();
      }
    }
    // Adding a user opens the users screen with its form.
    await user.clear(input);
    await user.type(input, "add a user");
    await user.click(within(bar).getByRole("option", { name: "Add a user" }));
    expect(await screen.findByRole("dialog", { name: "Add a user" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Add a user" })).not.toBeInTheDocument(),
    );
    // And making a token opens the tokens screen with its form.
    await user.keyboard("{Control>}k{/Control}");
    const again = await screen.findByRole("dialog", { name: "Command bar" });
    await user.type(within(again).getByRole("combobox"), "make an api token");
    await user.click(within(again).getByRole("option", { name: "Make an API token" }));
    expect(await screen.findByRole("dialog", { name: "Make an API token" })).toBeInTheDocument();
  });

  it("leaves out what the person may not do", async () => {
    const user = userEvent.setup();
    renderApp(signedIn({ ...ada, permissions: ["web.*"] }));
    await screen.findByRole("navigation", { name: "Main" });
    await user.keyboard("{Control>}k{/Control}");
    const bar = await screen.findByRole("dialog", { name: "Command bar" });
    await user.type(within(bar).getByRole("combobox"), "user");
    expect(within(bar).queryByRole("option", { name: "Users" })).not.toBeInTheDocument();
    expect(within(bar).queryByRole("option", { name: "Add a user" })).not.toBeInTheDocument();
    await user.clear(within(bar).getByRole("combobox"));
    await user.type(within(bar).getByRole("combobox"), "profile");
    expect(within(bar).getByRole("option", { name: "Profile" })).toBeInTheDocument();
  });

  it("stops viewing the panel as someone, and offers nothing of theirs to change", async () => {
    const load = vi.spyOn(page, "load").mockImplementation(() => {});
    let stopped = false;
    const user = userEvent.setup();
    renderApp(
      signedIn(
        {
          ...ada,
          user: { id: "user_2", name: "Bea", home: { level: "account", id: "acct_1" } },
          impersonation: {
            by: "user_1",
            name: "Ada",
            startedAt: "2026-10-15T10:00:00Z",
            endsAt: "2026-10-15T11:00:00Z",
          },
        },
        {
          "DELETE /api/v1/session/impersonation": () => {
            stopped = true;
            return new Response(null, { status: 204 });
          },
        },
      ),
    );
    await screen.findByRole("navigation", { name: "Main" });
    await user.keyboard("{Control>}k{/Control}");
    const bar = await screen.findByRole("dialog", { name: "Command bar" });
    const input = within(bar).getByRole("combobox");
    await user.type(input, "token");
    expect(
      within(bar).queryByRole("option", { name: "Make an API token" }),
    ).not.toBeInTheDocument();
    await user.clear(input);
    await user.type(input, "stop viewing");
    await user.click(within(bar).getByRole("option", { name: "Stop viewing as Bea" }));
    await waitFor(() => expect(load).toHaveBeenCalledWith("/"));
    expect(stopped).toBe(true);
  });
});

describe("helpers", () => {
  it("hide what people type into an alert channel's secret settings", () => {
    const secrets = ["token", "password"];
    const hints = secretHints(secrets);
    expect(hints.fields).toEqual({
      token: { widget: "password" },
      password: { widget: "password" },
    });
    // The same channel type's form keeps its hints from one render to the next.
    expect(secretHints(secrets)).toBe(hints);
    expect(secretHints(undefined)).toEqual({});
    expect(secretHints([])).toEqual({});
  });

  it("read sizes and initials as people write them", () => {
    expect(parseSize("2G")).toBe(2 * 1024 ** 3);
    expect(parseSize("512m")).toBe(512 * 1024 ** 2);
    expect(parseSize("1.5GiB")).toBe(1.5 * 1024 ** 3);
    expect(parseSize("lots")).toBeNull();
    expect(sizeText(2 * 1024 ** 3)).toBe("2G");
    expect(sizeText(1536 * 1024 ** 2)).toBe("1536M");
    expect(initials("Ada Lovelace")).toBe("AL");
    expect(initials("ada")).toBe("A");
    expect(initials("Ana María de la Cruz")).toBe("AC");
  });

  it("filter and export the audit log the same way", () => {
    const query = auditQuery({
      outcome: "denied",
      actor: "user_1",
      action: "core.user.*, *.delete",
      subject: "",
      kind: "core.account",
      since: "2026-10-01",
      until: "",
    });
    expect(query).toMatchObject({
      outcome: "denied",
      actor: "user_1",
      action: ["core.user.*", "*.delete"],
      kind: "core.account",
    });
    expect(query.since).toMatch(/^2026-(09-30|10-01)T/);
    const url = new URL(auditExportURL({ ...query, cursor: "c2" }, "csv"), "http://panel.test");
    expect(url.pathname).toBe("/api/v1/audit/export");
    expect(url.searchParams.getAll("action")).toEqual(["core.user.*", "*.delete"]);
    expect(url.searchParams.get("format")).toBe("csv");
    expect(url.searchParams.has("cursor")).toBe(false);
  });
});
