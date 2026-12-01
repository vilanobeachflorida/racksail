import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the automations module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("automations"), {
    fallbacks: kindWordFallbacks("automations"),
  });
});
