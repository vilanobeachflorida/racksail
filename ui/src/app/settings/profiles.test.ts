import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { createIntl } from "react-intl";
import { describe, expect, it } from "vitest";
import { selectKey } from "@/lib/i18n";
import onboarding from "../onboarding/messages/wizard/en.json";
import screens from "../screens/messages/en.json";

const document = JSON.parse(
  readFileSync(
    join(dirname(fileURLToPath(import.meta.url)), "..", "..", "..", "..", "spec", "openapi.json"),
    "utf8",
  ),
) as { components: { schemas: { Profile: { properties: { id: { enum: string[] } } } } } };

// The setup wizard and the modules page name the profiles the panel has in
// the person's language; the panel's English is only for a profile they
// don't know.
describe.each([
  ["the modules page", screens, "app.modules"],
  ["the setup wizard", onboarding, "onboarding"],
])("%s", (_, messages, prefix) => {
  const intl = createIntl({ locale: "en", messages });
  it.each(document.components.schemas.Profile.properties.id.enum)("names the %s profile", (id) => {
    const values = { profile: selectKey(id), name: "?", description: "?" };
    expect(intl.formatMessage({ id: `${prefix}.profileName` }, values)).not.toBe("?");
    expect(intl.formatMessage({ id: `${prefix}.profileDescription` }, values)).not.toBe("?");
  });
});
