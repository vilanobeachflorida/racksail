import { describe } from "vitest";
import {
  itChecksHomeCards,
  itLeavesTheHomeScreenConnections,
  modulesWithHomeCards,
} from "@/test/screens";
import { moduleIds } from "./registry";

describe("every module's home card, when the module can't answer", async () => {
  itChecksHomeCards(await modulesWithHomeCards(moduleIds));
});

describe("the home screen with every module on", () => {
  itLeavesTheHomeScreenConnections();
});
