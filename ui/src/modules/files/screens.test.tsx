import { describe } from "vitest";
import { itChecksEachScreen, kindWordFallbacks, moduleScreenPaths } from "@/test/screens";

describe("every screen of the files module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("files"), { fallbacks: kindWordFallbacks("files") });
});
