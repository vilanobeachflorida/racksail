import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the builder module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("builder"), {
    fallbacks: kindWordFallbacks("builder"),
  });
});
