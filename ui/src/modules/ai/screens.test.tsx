import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the ai module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("ai"), { fallbacks: kindWordFallbacks("ai") });
});
