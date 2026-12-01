import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the home module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("home"), { fallbacks: kindWordFallbacks("home") });
});
