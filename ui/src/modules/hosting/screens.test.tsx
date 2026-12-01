import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the hosting module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("hosting"), {
    fallbacks: kindWordFallbacks("hosting"),
  });
});
