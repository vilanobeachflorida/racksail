import { describe, expect, it } from "vitest";
import { loadModules } from "@/modules/registry";
import { emptyPanelKinds } from "@/test/empty-panel";
import { testQueryClient } from "@/test/render";
import { createAppRouter } from "./router";

const modules = await loadModules();
const router = createAppRouter(modules, testQueryClient());

/** The full path of the route the router shows at a path, as it was declared. */
function routeAt(path: string): string | undefined {
  const [, , found] = router.getMatchedRoutes(path);
  return found?.fullPath;
}

describe("the router", () => {
  it("leaves a new resource to the generic form where its module names no form of its own", () => {
    const paths = modules.flatMap((module) =>
      emptyPanelKinds(module.id)
        .filter((kind) => kind.creatable)
        .map((kind) => `/${module.id}/${kind.plural}/new`),
    );
    expect(paths).toEqual(
      expect.arrayContaining([
        "/builder/recipes/new",
        "/performance/comparisons/new",
        "/storage/disks/new",
        "/storage/volumes/new",
      ]),
    );
    // Either the generic form or the module's own, at the path it names.
    const taken = paths.filter(
      (path) => ![path, "/$module/$plural/new"].includes(routeAt(path) ?? ""),
    );
    expect(taken.map((path) => `${path}: ${routeAt(path)}`)).toEqual([]);
  });

  it("still shows a module's screen of one thing for its ID", () => {
    expect(routeAt("/storage/disks/disk_01k70000000000000000000001")).toBe(
      "/storage/disks/$diskId",
    );
    expect(routeAt("/storage/pools/new")).toBe("/storage/pools/new");
    expect(routeAt("/builder/recipes/brcp_01k70000000000000000000001/edit")).toBe(
      "/builder/recipes/$recipeId/edit",
    );
    expect(routeAt("/dns/zones/new")).toBe("/dns/zones/new");
  });
});
