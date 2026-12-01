import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the shares module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("shares"), { fallbacks: kindWordFallbacks("shares") });
});
