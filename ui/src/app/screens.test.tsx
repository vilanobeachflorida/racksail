import { describe } from "vitest";
import { itChecksEachScreen, sampleId } from "@/test/screens";

// The panel's own screens, which no module adds: home, settings, the
// activity screens and people and access.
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
