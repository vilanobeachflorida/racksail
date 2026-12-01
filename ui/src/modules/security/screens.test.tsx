import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the security module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("security"), {
    fallbacks: kindWordFallbacks("security"),
  });
});
