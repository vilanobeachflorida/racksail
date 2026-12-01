import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the vms module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("vms"), { fallbacks: kindWordFallbacks("vms") });
});
