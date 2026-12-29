import { describe } from "vitest";
import { itChecksEachScreen, sampleId } from "@/test/screens";

// The panel's own screens, which no module adds: home, settings, your own
// account, the activity screens and people and access.
const paths = [
  "/",
  "/settings",
  "/settings/general",
  "/settings/appearance",
  "/settings/appearance/theme",
  "/settings/modules",
  "/settings/rules",
  "/settings/notifications",
  "/settings/updates",
  "/settings/usb-stick",
  "/settings/power",
  "/settings/profile",
  "/settings/security",
  "/settings/sessions",
  "/settings/tokens",
  "/settings/ssh-keys",
  "/settings/sign-in",
  "/jobs",
  `/jobs/${sampleId}`,
  "/changes",
  `/changes/${sampleId}`,
  "/events",
  "/search",
  "/resources",
  "/welcome",
  "/users",
  `/users/${sampleId}`,
  "/accounts",
  `/accounts/${sampleId}`,
  "/roles",
  "/audit",
];

describe("every screen of the panel's own, on a new server", () => {
  itChecksEachScreen(paths);
});
