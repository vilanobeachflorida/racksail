import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the mail module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("mail"), { fallbacks: kindWordFallbacks("mail") });
});
