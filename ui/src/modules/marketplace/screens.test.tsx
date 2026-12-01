import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the marketplace module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("marketplace"), {
    fallbacks: kindWordFallbacks("marketplace"),
  });
});
