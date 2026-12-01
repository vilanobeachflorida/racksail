import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the storage module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("storage"), {
    fallbacks: kindWordFallbacks("storage"),
  });
});
