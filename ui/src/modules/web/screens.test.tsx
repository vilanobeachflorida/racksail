import { describe } from "vitest";
import { itChecksEachScreen, moduleScreenPaths } from "@/test/screens";

describe("every screen of the web module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("web"));
});
