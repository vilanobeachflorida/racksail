import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { cpSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer, type Server } from "node:http";
import path from "node:path";
import { crc32 } from "node:zlib";

/*
 * The catalog the journeys install from: items of the repository's own
 * catalog, published and signed with a key made for the run, as anyone
 * runs a catalog of their own. The simulated server has no network, so
 * the archives items download are stand-ins, which racksail dev serves at
 * the items' own addresses (--downloads), with the checksums in the
 * published recipes rewritten to match them.
 */

/**
 * The items the journeys install: a static site. A container app's install
 * would wait out its health check, since racksail dev runs no container's
 * process to answer it.
 */
export const catalogItems = ["apps/static-site"];

/** What the journeys' catalog is made of, once published. */
export interface PublishedCatalog {
  /** The published catalog, to serve over HTTP. */
  dir: string;
  /** Its public key, as the catalog's .pub file has it. */
  key: string;
  /** The stand-ins of the archives its items download, by host and path. */
  downloads: string;
}

/**
 * A zip archive of the files given, stored without compression, as small
 * a zip as unpackers take.
 */
export function zip(files: Record<string, string>): Buffer {
  const locals: Buffer[] = [];
  const centrals: Buffer[] = [];
  let offset = 0;
  // 2026-01-01 00:00 in MS-DOS time.
  const time = 0;
  const date = ((2026 - 1980) << 9) | (1 << 5) | 1;
  for (const [name, content] of Object.entries(files)) {
    const data = Buffer.from(content);
    const fileName = Buffer.from(name);
    const crc = crc32(data);
    const local = Buffer.alloc(30);
    local.writeUInt32LE(0x04034b50, 0);
    local.writeUInt16LE(20, 4);
    local.writeUInt16LE(0, 6);
    local.writeUInt16LE(0, 8);
    local.writeUInt16LE(time, 10);
    local.writeUInt16LE(date, 12);
    local.writeUInt32LE(crc, 14);
    local.writeUInt32LE(data.length, 18);
    local.writeUInt32LE(data.length, 22);
    local.writeUInt16LE(fileName.length, 26);
    local.writeUInt16LE(0, 28);
    locals.push(local, fileName, data);

    const central = Buffer.alloc(46);
    central.writeUInt32LE(0x02014b50, 0);
    central.writeUInt16LE(20, 4);
    central.writeUInt16LE(20, 6);
    central.writeUInt16LE(0, 8);
    central.writeUInt16LE(0, 10);
    central.writeUInt16LE(time, 12);
    central.writeUInt16LE(date, 14);
    central.writeUInt32LE(crc, 16);
    central.writeUInt32LE(data.length, 20);
    central.writeUInt32LE(data.length, 24);
    central.writeUInt16LE(fileName.length, 28);
    // Extra field, comment, disk, internal attributes: none.
    // A regular file anyone may read, in the attributes' upper half.
    central.writeUInt32LE(0o100644 * 0x10000, 38);
    central.writeUInt32LE(offset, 42);
    centrals.push(central, fileName);
    offset += local.length + fileName.length + data.length;
  }
  const directory = Buffer.concat(centrals);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(Object.keys(files).length, 8);
  end.writeUInt16LE(Object.keys(files).length, 10);
  end.writeUInt32LE(directory.length, 12);
  end.writeUInt32LE(offset, 16);
  return Buffer.concat([...locals, directory, end]);
}

/** The static site's first files, standing in for HTML5 Boilerplate's release. */
export const standInSite: Record<string, string> = {
  "index.html":
    '<!doctype html>\n<html lang="en">\n<head><meta charset="utf-8"><title>Starter site</title></head>\n' +
    "<body><h1>Starter site</h1><p>Installed from the catalog.</p></body>\n</html>\n",
  "404.html": '<!doctype html>\n<html lang="en"><head><meta charset="utf-8"><title>Not found</title></head><body><h1>Not found</h1></body></html>\n',
  "robots.txt": "User-agent: *\nAllow: /\n",
};

/**
 * Points a recipe's downloads at the stand-in: the checksum and size the
 * recipe pins become the stand-in's, and the stand-in goes where
 * racksail dev serves it from for the download's address.
 */
export function standIn(recipe: string, archive: Buffer, downloads: string): string {
  const url = /^\s*url:\s*(https:\/\/\S+)\s*$/m.exec(recipe)?.[1];
  if (!url) {
    throw new Error("the recipe downloads nothing");
  }
  const target = new URL(url);
  const file = path.join(downloads, target.host, ...target.pathname.split("/").filter(Boolean));
  mkdirSync(path.dirname(file), { recursive: true });
  writeFileSync(file, archive);
  const sha256 = createHash("sha256").update(archive).digest("hex");
  return recipe
    .replace(/^(\s*sha256:\s*)[0-9a-f]{64}[ \t]*$/m, `$1${sha256}`)
    .replace(/^(\s*size:\s*)\d+[ \t]*$/m, `$1${archive.length}`);
}

/** The line of a key file that holds the key, after its comments. */
export function keyLine(file: string): string {
  const line = file
    .split("\n")
    .map((l) => l.trim())
    .find((l) => l !== "" && !l.startsWith("#"));
  if (!line) {
    throw new Error("the key file holds no key");
  }
  return line;
}

/**
 * Publishes the journeys' catalog under work with the repository's catalog
 * tool: copies the items, gives the static site its stand-in, makes a
 * signing key and builds the signed index.
 */
export function publishCatalog(repo: string, work: string, go = process.env.GO ?? "go"): PublishedCatalog {
  const source = path.join(work, "catalog-source");
  const dir = path.join(work, "catalog");
  const downloads = path.join(work, "downloads");
  for (const d of [source, dir, downloads]) {
    rmSync(d, { recursive: true, force: true });
  }
  mkdirSync(source, { recursive: true });
  // No maintenance.yaml: the official one features and flags items this
  // catalog doesn't carry, which the catalog tool refuses.
  for (const item of catalogItems) {
    cpSync(path.join(repo, "catalog", item), path.join(source, item), { recursive: true });
  }
  const recipe = path.join(source, "apps", "static-site", "recipe.yaml");
  writeFileSync(recipe, standIn(readFileSync(recipe, "utf8"), zip(standInSite), downloads));

  const privateKey = path.join(work, "catalog.key");
  const publicKey = path.join(work, "catalog.pub");
  rmSync(privateKey, { force: true });
  rmSync(publicKey, { force: true });
  const tool = (...args: string[]) =>
    execFileSync(go, ["run", "./catalog/tool", ...args], { cwd: repo, stdio: ["ignore", "pipe", "inherit"] });
  tool("keygen", "-private", privateKey, "-public", publicKey);
  tool("index", "-dir", source, "-out", dir, "-key", privateKey, "-public", publicKey, "-name", "journeys");
  return { dir, key: keyLine(readFileSync(publicKey, "utf8")), downloads };
}

const types: Record<string, string> = {
  ".json": "application/json",
  ".sig": "application/octet-stream",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".md": "text/markdown; charset=utf-8",
  ".yaml": "application/yaml",
};

/** Serves a published catalog on a loopback port of its own. */
export async function serveCatalog(dir: string): Promise<{ url: string; close: () => Promise<void> }> {
  const root = path.resolve(dir);
  const server: Server = createServer((req, res) => {
    const name = decodeURIComponent(new URL(req.url ?? "/", "http://catalog").pathname);
    const file = path.resolve(root, `.${name}`);
    if ((file !== root && !file.startsWith(root + path.sep)) || !existsSync(file) || req.method !== "GET") {
      res.writeHead(404).end();
      return;
    }
    try {
      const data = readFileSync(file);
      res.writeHead(200, { "Content-Type": types[path.extname(file)] ?? "application/octet-stream" }).end(data);
    } catch {
      res.writeHead(404).end();
    }
  });
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const address = server.address();
  const port = typeof address === "object" && address ? address.port : 0;
  return {
    url: `http://127.0.0.1:${port}`,
    close: () => new Promise((resolve) => server.close(() => resolve())),
  };
}
