import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the databases module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("databases"), {
    fallbacks: kindWordFallbacks("databases"),
  });
});
