import { describe } from "vitest";
import { itChecksEachScreen, kindFieldFallbacks, kindScreenPaths } from "@/test/screens";

// Every kind has the generic screens, which those without screens of their
// own are shown in. The core's catalog names few of its kinds' fields, so
// their names in English, the fallback, may show.
describe("the generic screens of every core kind, on a new server", () => {
  itChecksEachScreen(kindScreenPaths("core"), {}, kindFieldFallbacks("core"));
});
