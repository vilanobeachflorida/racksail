import { mkdirSync } from "node:fs";
import path from "node:path";
import { publishCatalog } from "./catalog";
import { repo } from "./panel";

/**
 * Publishes the journeys' catalog once for the run, and tells the workers
 * where it is: they serve it to their panels, which download its items'
 * stand-in archives from it too.
 */
export default function globalSetup() {
  const work = path.resolve(repo, process.env.RACKSAIL_E2E_JOURNEY_WORK ?? "build/e2e-journeys/work");
  mkdirSync(work, { recursive: true });
  const catalog = publishCatalog(repo, work);
  process.env.RACKSAIL_E2E_JOURNEY_CATALOG = catalog.dir;
  process.env.RACKSAIL_E2E_JOURNEY_CATALOG_KEY = catalog.key;
  process.env.RACKSAIL_E2E_JOURNEY_DOWNLOADS = catalog.downloads;
}
