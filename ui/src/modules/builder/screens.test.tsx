import { describe } from "vitest";
import { itChecksEachScreen, moduleScreenPaths } from "@/test/screens";

describe("every screen of the builder module, on a new server", async () => {
  itChecksEachScreen(await moduleScreenPaths("builder"));
});
