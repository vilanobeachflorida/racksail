import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the monitoring module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("monitoring"), {
    fallbacks: kindWordFallbacks("monitoring"),
    // The logs ask whose journal to search before they show any.
    prompts: ["/monitoring/logs"],
  });
});
