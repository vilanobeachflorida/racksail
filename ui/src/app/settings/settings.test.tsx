import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import screenMessages from "@/app/screens/messages/en.json";
import { horizontalLogo } from "@/design/brand";
import { builtinTheme, themeSpec } from "@/design/theme/spec";
import { themeToJSON } from "@/design/theme/validate";
import { shellMessages } from "@/lib/i18n";
import { axeTimeout, axeViolations } from "@/test/axe";
import { fakeApi, json, renderShell } from "@/test/render";

afterEach(() => {
  vi.restoreAllMocks();
});

const routes: Parameters<typeof fakeApi>[0] = {
  "GET /api/v1/jobs": () => json({ jobs: [] }),
  "GET /api/v1/events": () => json({ events: [] }),
};

async function editor(more: Parameters<typeof fakeApi>[0] = {}) {
  const result = renderShell({
    modules: [],
    messages: shellMessages,
    api: fakeApi({ ...routes, ...more }),
    path: "/settings/appearance/theme",
  });
  await screen.findByRole("heading", { level: 1, name: "Theme editor" });
  return result;
}

const layerStyle = () => document.head.querySelector("style[data-rs-theme-layer]");

/** Exports the theme as JSON and returns what the file holds. */
async function exported(
  user: ReturnType<typeof userEvent.setup>,
): Promise<Record<string, unknown>> {
  let file: Blob | undefined;
  const create = vi.spyOn(URL, "createObjectURL").mockImplementation((blob) => {
    file = blob as Blob;
    return "blob:theme";
  });
  const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
  await user.click(screen.getByRole("button", { name: "Export JSON" }));
  create.mockRestore();
  click.mockRestore();
  return JSON.parse(await (file as Blob).text());
}

/** The theme passes every check and can be exported and tried. */
function accepted() {
  expect(
    screen.getByText("Every check passes, so the panel will accept this theme."),
  ).toBeInTheDocument();
  for (const name of ["Export theme.yaml", "Export JSON", "Try on the whole panel"]) {
    expect(screen.getByRole("button", { name })).toBeEnabled();
  }
}

describe("the theme editor", () => {
  it("checks contrast as colors change", async () => {
    const user = userEvent.setup();
    await editor();
    expect(
      screen.getByText("Every check passes, so the panel will accept this theme."),
    ).toBeInTheDocument();
    const checker = screen.getByRole("region", { name: "Contrast checker" });
    expect(within(checker).getByText(/^All \d+ checks pass WCAG 2.2 AA.$/)).toBeInTheDocument();
    expect(within(checker).getByRole("table", { name: "Light mode" })).toBeInTheDocument();

    const text = screen.getByRole("textbox", { name: "Text" });
    await user.clear(text);
    expect(text).toHaveAccessibleDescription("Use #RRGGBB.");
    await user.type(text, "#FFFFFF");
    expect(text).not.toHaveAccessibleDescription("Use #RRGGBB.");
    expect(
      await screen.findByText(/problems to fix before the theme can be used$/),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        /^Light mode: Text on Page surface has a contrast of [\d.]+:1 and needs 4\.5:1\./,
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Export theme.yaml" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Export JSON" })).toBeDisabled();

    expect(within(checker).getByText(/checks fail WCAG 2.2 AA.$/)).toBeInTheDocument();
    await user.click(within(checker).getByRole("switch", { name: "Only failing checks" }));
    const rows = within(checker).getAllByRole("row").slice(1);
    expect(rows.length).toBeGreaterThan(0);
    for (const row of rows) {
      expect(row).toHaveTextContent("Fails");
    }

    await user.click(screen.getByRole("button", { name: "Start over" }));
    expect(
      screen.getByText("Every check passes, so the panel will accept this theme."),
    ).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: "Text" })).not.toHaveValue("#FFFFFF");
  });

  it("previews the top bar with Racksail's logo drawn, not its name typed beside the mark", async () => {
    await editor();
    for (const mode of ["light", "dark"]) {
      const preview = screen.getByRole("img", { name: `Preview in ${mode} mode` });
      const bar = preview.querySelector("[inert] > div") as HTMLElement;
      expect(bar.querySelector(`svg[viewBox="${horizontalLogo.viewBox}"]`)).not.toBeNull();
      expect(within(bar).queryByText("Racksail")).not.toBeInTheDocument();
    }
  });

  it("starts from a built-in theme", async () => {
    const user = userEvent.setup();
    await editor();
    await user.click(screen.getByRole("combobox", { name: "Start from" }));
    await user.click(await screen.findByRole("option", { name: "High contrast" }));
    await user.click(screen.getByRole("tab", { name: "Details" }));
    expect(screen.getByRole("textbox", { name: "Name" })).toHaveValue("High contrast");
    expect(screen.getByRole("textbox", { name: /^ID/ })).toHaveValue("high-contrast");
  });

  it("imports theme files and explains what's wrong with them", async () => {
    const user = userEvent.setup();
    await editor();
    const input = screen.getByLabelText("Import", { selector: "input" });
    await user.upload(input, new File(["tokens: [unclosed"], "broken.yaml"));
    expect(
      await screen.findByText(
        "The file isn't valid YAML or JSON. Check it in an editor and import it again.",
      ),
    ).toBeInTheDocument();

    await user.upload(
      input,
      new File(["name: Loud\ntokens:\n  light:\n    criticalDanger: '#FF0000'\n"], "loud.yaml"),
    );
    expect(
      await screen.findByText(
        /^Themes can't set protected colors \(tokens\.light\.criticalDanger\)\./,
      ),
    ).toBeInTheDocument();

    await user.upload(input, new File(["id: Not An ID\n"], "partial.yaml"));
    expect(await screen.findByText(/^id: /)).toBeInTheDocument();

    await user.upload(input, new File([themeToJSON(builtinTheme("compact"))], "compact.json"));
    expect(await screen.findByText("Imported Compact")).toBeInTheDocument();
    expect(screen.queryByText("The file couldn't be imported")).not.toBeInTheDocument();
    await user.click(screen.getByRole("tab", { name: "Details" }));
    expect(screen.getByRole("textbox", { name: "Name" })).toHaveValue("Compact");
  });

  it("exports the theme as theme.yaml or JSON", async () => {
    const user = userEvent.setup();
    const files: Blob[] = [];
    vi.spyOn(URL, "createObjectURL").mockImplementation((blob) => {
      files.push(blob as Blob);
      return "blob:theme";
    });
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    await editor();

    await user.click(screen.getByRole("button", { name: "Export JSON" }));
    expect((click.mock.contexts[0] as HTMLAnchorElement).download).toBe("racksail.json");
    expect(JSON.parse(await (files[0] as Blob).text())).toMatchObject({
      id: "racksail",
      name: "Racksail",
    });

    await user.click(screen.getByRole("button", { name: "Export theme.yaml" }));
    await waitFor(() => expect(click).toHaveBeenCalledTimes(2));
    expect((click.mock.contexts[1] as HTMLAnchorElement).download).toBe("racksail.yaml");
    expect(await (files[1] as Blob).text()).toMatch(/^id: racksail$/m);
  });

  it("makes the theme's catalog item, and says what keeps it out of a catalog", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const sent: Record<string, unknown>[] = [];
    let refuse: "" | "fields" | "files" = "";
    const files: Blob[] = [];
    vi.spyOn(URL, "createObjectURL").mockImplementation((blob) => {
      files.push(blob as Blob);
      return "blob:item";
    });
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    const problem = (location: string, reason: string) => ({
      location,
      code: "core.bad_value",
      message: `This value isn't valid: ${reason}.`,
      params: { reason },
    });
    await editor({
      "POST /api/v1/themes/catalog-items": async (request) => {
        sent.push(await request.json());
        if (refuse === "files") {
          return json(
            {
              type: "about:blank",
              status: 409,
              code: "themes.file_missing",
              detail:
                "The theme's file logo.svg isn't kept any more. Upload the theme's package again.",
              params: { path: "logo.svg" },
            },
            409,
          );
        }
        if (refuse === "fields") {
          return json(
            {
              type: "about:blank",
              status: 422,
              code: "core.invalid",
              errors: [
                problem(
                  "body.theme",
                  "assets.logoLight refers to logo.svg, which isn't in the package",
                ),
                problem("body.maintainers", "needs at least one maintainer with a GitHub account"),
              ],
            },
            422,
          );
        }
        return new Response(new Uint8Array([0x50, 0x4b, 3, 4]), {
          headers: { "Content-Type": "application/zip" },
        });
      },
    });

    await user.click(screen.getByRole("button", { name: "Make catalog item" }));
    let dialog = await screen.findByRole("dialog", { name: "Make a catalog item of Racksail" });
    expect(await axeViolations(dialog)).toEqual([]);
    await user.type(
      within(dialog).getByRole("textbox", { name: "Summary" }),
      "Racksail's own colors",
    );
    await user.type(within(dialog).getByRole("textbox", { name: "Categories" }), "blue, light");
    expect(within(dialog).getByRole("textbox", { name: "Name of maintainer 1" })).toHaveValue(
      "Racksail",
    );
    await user.type(
      within(dialog).getByRole("textbox", { name: "GitHub login of maintainer 1" }),
      "@racksail",
    );
    await user.click(within(dialog).getByRole("button", { name: "Add a maintainer" }));
    await user.type(within(dialog).getByRole("textbox", { name: "Name of maintainer 2" }), "Ada");
    await user.click(within(dialog).getByRole("button", { name: "Make item" }));

    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(sent[0]).toMatchObject({
      summary: "Racksail's own colors",
      categories: ["blue", "light"],
      licenseClass: "open-source",
      maintainers: [{ name: "Racksail", github: "racksail" }, { name: "Ada" }],
      theme: { id: "racksail", name: "Racksail" },
    });
    expect(sent[0]).not.toHaveProperty("files");
    expect((click.mock.contexts[0] as HTMLAnchorElement).download).toBe(
      `racksail-${builtinTheme("racksail").version}.zip`,
    );
    expect(files[0]?.size).toBe(4);
    expect(await screen.findByText(/^Saved the catalog item of Racksail\./)).toBeInTheDocument();

    refuse = "fields";
    await user.click(screen.getByRole("button", { name: "Make catalog item" }));
    dialog = await screen.findByRole("dialog", { name: "Make a catalog item of Racksail" });
    await user.type(
      within(dialog).getByRole("textbox", { name: "Summary" }),
      "Racksail's own colors",
    );
    await user.click(within(dialog).getByRole("button", { name: "Make item" }));
    const refused = await within(dialog).findByText("The theme can't be a catalog item yet");
    expect(refused.closest('[role="alert"]')).toHaveTextContent(
      /logo\.svg, which isn't in the package/,
    );
    expect(
      within(dialog).getByText(/needs at least one maintainer with a GitHub account/),
    ).toBeInTheDocument();

    // What isn't about a field is said as a whole.
    refuse = "files";
    await user.click(within(dialog).getByRole("button", { name: "Make item" }));
    expect(await within(dialog).findByText(/logo\.svg isn't kept any more/)).toBeInTheDocument();
    expect(click).toHaveBeenCalledTimes(1);
  });

  it("tries the theme on the whole panel until stopped or left", async () => {
    const user = userEvent.setup();
    const { router } = await editor();
    expect(layerStyle()).toBeNull();
    await user.click(screen.getByRole("button", { name: "Try on the whole panel" }));
    await waitFor(() => expect(layerStyle()).not.toBeNull());
    expect(layerStyle()?.textContent).toContain("@layer rs-theme");
    await user.click(screen.getByRole("button", { name: "Stop trying" }));
    await waitFor(() => expect(layerStyle()).toBeNull());

    await user.click(screen.getByRole("button", { name: "Try on the whole panel" }));
    await waitFor(() => expect(layerStyle()).not.toBeNull());
    await router.navigate({ to: "/settings" });
    await waitFor(() => expect(layerStyle()).toBeNull());
  });

  it("won't try a theme with problems, and stops trying one that gets them", async () => {
    const user = userEvent.setup();
    await editor();
    const tryButton = screen.getByRole("button", { name: "Try on the whole panel" });
    await user.click(tryButton);
    await waitFor(() => expect(layerStyle()).not.toBeNull());

    // A broken shadow or length would go straight into the page's CSS.
    const text = screen.getByRole("textbox", { name: "Text" });
    await user.clear(text);
    await user.type(text, "#FFFFFF");
    await waitFor(() => expect(layerStyle()).toBeNull());
    expect(
      screen.getByText(/^Stopped trying the theme on the whole panel: it has problems/),
    ).toBeInTheDocument();
    const blocked = screen.getByRole("button", { name: "Try on the whole panel" });
    expect(blocked).toBeDisabled();
    expect(blocked).toHaveAccessibleDescription(/^Stopped trying the theme/);

    await user.click(screen.getByRole("button", { name: "Start over" }));
    expect(screen.getByRole("button", { name: "Try on the whole panel" })).toBeEnabled();
  });

  it("refuses translucent colors except the overlay", async () => {
    const user = userEvent.setup();
    await editor();
    const overlay = screen.getByRole("textbox", { name: "Overlay" });
    await user.clear(overlay);
    await user.type(overlay, "#01214F80");
    expect(overlay).not.toHaveAccessibleDescription(/Use/);
    const text = screen.getByRole("textbox", { name: "Text" });
    await user.clear(text);
    await user.type(text, "#0B1B3300");
    expect(text).toHaveAccessibleDescription("Use #RRGGBB.");
    expect(
      screen.getByText("Every check passes, so the panel will accept this theme."),
    ).toBeInTheDocument();
  });

  it("edits and checks the console palette", async () => {
    const user = userEvent.setup();
    await editor();
    // The editor's tabs come first; the contrast checker has a Console tab too.
    await user.click(screen.getAllByRole("tab", { name: "Console" })[0] as HTMLElement);
    const preview = screen.getByRole("region", { name: "Console preview" });
    expect(preview).toHaveTextContent("Last night's backup failed");
    const background = screen.getByRole("textbox", { name: "Background" });
    expect(background).toHaveValue("#01214F");
    await user.clear(background);
    await user.type(background, "#FFFFFF");
    expect(
      await screen.findByText(
        /^Console: Text on Background has a contrast of [\d.]+:1 and needs 4\.5:1\./,
      ),
    ).toBeInTheDocument();
    const checker = screen.getByRole("region", { name: "Contrast checker" });
    await user.click(within(checker).getByRole("tab", { name: "Console" }));
    expect(within(checker).getByText("errors in the console")).toBeInTheDocument();

    // Emptying a color brings back Racksail's.
    await user.clear(background);
    expect(
      await screen.findByText("Every check passes, so the panel will accept this theme."),
    ).toBeInTheDocument();
  });

  // The panel accepts a theme without its optional fields, so emptying one
  // leaves it out rather than making the theme one the panel refuses.
  it("leaves out an author and description that are cleared", async () => {
    const user = userEvent.setup();
    await editor();
    await user.click(screen.getByRole("tab", { name: "Details" }));
    await user.clear(screen.getByRole("textbox", { name: "Author" }));
    await user.clear(screen.getByRole("textbox", { name: "Description" }));
    accepted();
    const theme = await exported(user);
    expect(theme).not.toHaveProperty("author");
    expect(theme).not.toHaveProperty("description");
    expect(theme).toMatchObject({ id: "racksail", name: "Racksail" });
  });

  it("leaves out a type scale, weights and lengths that are cleared", async () => {
    const user = userEvent.setup();
    await editor();
    await user.click(screen.getByRole("tab", { name: "Type" }));
    await user.clear(screen.getByRole("spinbutton", { name: "Type scale" }));
    await user.clear(screen.getByRole("spinbutton", { name: "Bold weight" }));
    await user.clear(screen.getByRole("textbox", { name: "Base text size" }));
    accepted();
    await user.click(screen.getByRole("tab", { name: "Shape and motion" }));
    for (const size of ["Small", "Medium", "Large", "Extra large"]) {
      await user.clear(screen.getByRole("textbox", { name: `${size} corners` }));
    }
    accepted();
    const tokens = (await exported(user)).tokens as Record<string, Record<string, unknown>>;
    expect(tokens.typography).not.toHaveProperty("scale");
    expect(tokens.typography).not.toHaveProperty("baseSize");
    expect(tokens.typography?.weights).toEqual({ regular: 400, medium: 500, semibold: 600 });
    expect(tokens).not.toHaveProperty("radius");
  });

  it("leaves out the console palette once every color of it is cleared", async () => {
    const user = userEvent.setup();
    await editor();
    await user.click(screen.getAllByRole("tab", { name: "Console" })[0] as HTMLElement);
    for (const name of ["Background", "Text", "Accent", "Success", "Warning", "Danger"]) {
      await user.clear(screen.getByRole("textbox", { name }));
    }
    accepted();
    expect(await exported(user)).not.toHaveProperty("console");
  });

  it("keeps what's typed into a length out of the previews' styles until it's one", async () => {
    const user = userEvent.setup();
    await editor();
    await user.click(screen.getByRole("tab", { name: "Shape and motion" }));
    const corners = screen.getByRole("textbox", { name: "Small corners" });
    await user.clear(corners);
    // {{ types a {.
    await user.type(corners, "4px}main{{display:none}x{{");
    const styles = () =>
      [...document.head.querySelectorAll("style")].map((s) => s.textContent ?? "").join("\n");
    expect(styles()).not.toContain("main{");
    expect(styles()).not.toContain("--rs-radius-sm");
    expect(screen.getByText(/^tokens\.radius\.sm: /)).toBeInTheDocument();
    expect(screen.getAllByRole("img", { name: /^Preview in (light|dark) mode$/ })).toHaveLength(2);
    await user.clear(corners);
    await user.type(corners, "3px");
    await waitFor(() => expect(styles()).toContain("--rs-radius-sm: 3px;"));
  });

  it("asks for the files of a font the panel doesn't have", async () => {
    const user = userEvent.setup();
    await editor();
    await user.click(screen.getByRole("tab", { name: "Type" }));
    const family = screen.getByRole("textbox", { name: "Text font" });
    await user.clear(family);
    await user.type(family, "Acme Sans");
    expect(
      await screen.findByText(/^The panel doesn't have the font Acme Sans for text\./),
    ).toBeInTheDocument();
    await user.type(screen.getByRole("textbox", { name: "Text font files" }), "fonts/acme.woff2");
    expect(
      await screen.findByText("Every check passes, so the panel will accept this theme."),
    ).toBeInTheDocument();
  });

  it("names every checked pair and status hue in the user's language", () => {
    for (const pair of [...themeSpec.pairs, ...themeSpec.consolePairs]) {
      expect(screenMessages).toHaveProperty([
        `app.theme.purpose.${pair.foreground}.${pair.background}`,
      ]);
    }
    for (const meaning of themeSpec.meanings) {
      expect(screenMessages).toHaveProperty([`app.theme.hue.${meaning.token}`]);
    }
  });

  it("has no problems axe can find", { timeout: axeTimeout(5) }, async () => {
    const user = userEvent.setup();
    await editor();
    expect(await axeViolations(document, { page: true })).toEqual([]);
    for (const tab of ["Type", "Shape and motion", "Console", "Details"]) {
      await user.click(screen.getAllByRole("tab", { name: tab })[0] as HTMLElement);
      expect(await axeViolations(document, { page: true })).toEqual([]);
    }
  });
});
