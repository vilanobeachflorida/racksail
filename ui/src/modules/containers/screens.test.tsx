import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the containers module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("containers"), {
    fallbacks: kindWordFallbacks("containers"),
  });
});
