import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the migration module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("migration"), {
    fallbacks: kindWordFallbacks("migration"),
  });
});
