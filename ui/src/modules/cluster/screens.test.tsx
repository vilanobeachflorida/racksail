import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the cluster module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("cluster"), {
    fallbacks: kindWordFallbacks("cluster"),
  });
});
