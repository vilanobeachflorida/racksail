import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the network module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("network"), {
    fallbacks: kindWordFallbacks("network"),
  });
});
