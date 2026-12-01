import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the performance module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("performance"), {
    fallbacks: kindWordFallbacks("performance"),
  });
});
