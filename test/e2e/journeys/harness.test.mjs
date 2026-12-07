// What the journeys run on besides the panel: the catalog they publish and
// serve, the scripted model provider, the webhook receiver, the codes an
// authenticator app shows, and where each worker's panel listens.
//
//   node --test journeys/harness.test.mjs
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { request } from "node:http";
import { tmpdir } from "node:os";
import path from "node:path";
import { test } from "node:test";
import { crc32 } from "node:zlib";
import { keyLine, serveCatalog, standIn, zip } from "./catalog.ts";
import { panelAddress, panelArguments } from "./panel.ts";
import { chunks, offered, round, scriptedProvider } from "./provider.ts";
import { receiver } from "./receiver.ts";
import { Authenticator, base32, totp } from "./totp.ts";

/** The files of a zip archive, read back as an unpacker reads them: from its central directory. */
function unzip(archive) {
  const end = archive.length - 22;
  assert.equal(archive.readUInt32LE(end), 0x06054b50, "the archive ends with its directory's end");
  const count = archive.readUInt16LE(end + 10);
  let at = archive.readUInt32LE(end + 16);
  const files = {};
  for (let i = 0; i < count; i++) {
    assert.equal(archive.readUInt32LE(at), 0x02014b50, "a directory entry");
    const crc = archive.readUInt32LE(at + 16);
    const size = archive.readUInt32LE(at + 24);
    const nameLength = archive.readUInt16LE(at + 28);
    const local = archive.readUInt32LE(at + 42);
    const name = archive.subarray(at + 46, at + 46 + nameLength).toString();
    assert.equal(archive.readUInt32LE(local), 0x04034b50, `${name}'s own header`);
    assert.equal(archive.readUInt16LE(local + 8), 0, `${name} is stored as it is`);
    const start = local + 30 + archive.readUInt16LE(local + 26) + archive.readUInt16LE(local + 28);
    const data = archive.subarray(start, start + size);
    assert.equal(crc32(data), crc, `${name}'s checksum`);
    files[name] = data.toString();
    at += 46 + nameLength;
  }
  return files;
}

/** Asks a server on the loopback for a path as written, without a client tidying it first. */
function get(url, pathname, method = "GET", body) {
  const { port } = new URL(url);
  return new Promise((resolve, reject) => {
    const req = request({ host: "127.0.0.1", port, path: pathname, method, agent: false }, (res) => {
      const parts = [];
      res.on("data", (part) => parts.push(part));
      res.on("end", () => resolve({ status: res.statusCode, headers: res.headers, body: Buffer.concat(parts).toString() }));
    });
    req.on("error", reject);
    req.end(body);
  });
}

/** The events of a server-sent event stream, parsed. */
function events(stream) {
  return stream
    .split("\n\n")
    .filter(Boolean)
    .map((event) => event.replace(/^data: /, ""))
    .map((data) => (data === "[DONE]" ? data : JSON.parse(data)));
}

test("a zip holds the files given, as unpackers read them", () => {
  const files = { "index.html": "<h1>Hello</h1>\n", "css/site.css": "body { margin: 0 }\n", "empty.txt": "" };
  assert.deepEqual(unzip(zip(files)), files);
});

test("a recipe downloads its stand-in, with the stand-in's checksum and size", () => {
  const downloads = mkdtempSync(path.join(tmpdir(), "journeys-"));
  try {
    const recipe = [
      "download:",
      "  url: https://github.com/example/site/archive/v1.2.zip",
      `  sha256: ${"0".repeat(64)}`,
      "  size: 1234",
      "",
    ].join("\n");
    const archive = Buffer.from("stand-in");
    const sha256 = createHash("sha256").update(archive).digest("hex");
    assert.equal(
      standIn(recipe, archive, downloads),
      ["download:", "  url: https://github.com/example/site/archive/v1.2.zip", `  sha256: ${sha256}`, "  size: 8", ""].join("\n"),
    );
    const served = readFileSync(path.join(downloads, "github.com", "example", "site", "archive", "v1.2.zip"));
    assert.deepEqual(served, archive);
    assert.throws(() => standIn("name: nothing to download\n", archive, downloads), /downloads nothing/);
  } finally {
    rmSync(downloads, { recursive: true, force: true });
  }
});

test("a key file's key is its first line that isn't a comment", () => {
  assert.equal(keyLine("# The journeys' catalog\n\n  RWQkey123  \n# trailing\n"), "RWQkey123");
  assert.throws(() => keyLine("# only a comment\n\n"), /holds no key/);
});

test("the codes are RFC 6238's for its secret", () => {
  // RFC 6238's SHA-1 secret, the ASCII 12345678901234567890, in base32;
  // its eight-digit codes end in these six.
  const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ";
  assert.equal(base32(secret).toString(), "12345678901234567890");
  for (const [seconds, code] of [
    [59, "287082"],
    [1111111109, "081804"],
    [1111111111, "050471"],
    [1234567890, "005924"],
    [2000000000, "279037"],
    [20000000000, "353130"],
  ]) {
    assert.equal(totp(secret, Math.floor(seconds / 30)), code, `at ${seconds}`);
  }
  assert.equal(base32("mzxw 6ytb oi======").toString(), "foobar", "spaces, padding and case don't count");
  assert.throws(() => base32("MZXW1"), /1 isn't base32/);
});

test("an authenticator shows each time step's code once", async () => {
  const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ";
  // The second code is asked for at the end of the first time step, so it
  // waits for the next one.
  const times = [0, 29_999, 29_999, 30_000];
  const now = () => times.shift() ?? 30_000;
  const authenticator = new Authenticator(secret);
  assert.equal(await authenticator.code(now), totp(secret, 0));
  assert.equal(await authenticator.code(now), totp(secret, 1));
  assert.equal(times.length, 0);
});

test("a script's step is how many answers came since the person last wrote", () => {
  const user = { role: "user", content: "Add a zone" };
  const call = { role: "assistant", tool_calls: [{ id: "call_1", function: { name: "find_tools", arguments: "{}" } }] };
  const result = { role: "tool", tool_call_id: "call_1", content: "found" };
  assert.equal(round([{ role: "system", content: "Be brief." }, user]), 0);
  assert.equal(round([user, call, result]), 1);
  assert.equal(round([user, call, result, call, result]), 2);
  assert.equal(round([user, call, result, { role: "assistant", content: "Done." }, user]), 0);
  assert.deepEqual(offered({ model: "m", messages: [], tools: [{ function: { name: "find_tools" } }, { function: { name: "search_docs" } }] }), [
    "find_tools",
    "search_docs",
  ]);
  assert.deepEqual(offered({ model: "m", messages: [] }), []);
});

test("an answer streams as the chat completions API streams one", () => {
  const text = events(chunks("scripted-model", { text: "The zone is ready." }).join(""));
  assert.equal(text.at(-1), "[DONE]");
  const said = text
    .slice(0, -1)
    .map((e) => e.choices[0].delta.content ?? "")
    .join("");
  assert.equal(said, "The zone is ready.");
  assert.equal(text.at(-2).choices[0].finish_reason, "stop");
  assert.equal(text.at(-2).usage.total_tokens, 144);
  assert.ok(text.slice(0, -1).every((e) => e.object === "chat.completion.chunk" && e.model === "scripted-model"));

  const calls = events(chunks("scripted-model", { toolCalls: [{ name: "createDnsZone", arguments: { body: { spec: { name: "example.net" } } } }] }, 3).join(""));
  const call = calls.find((e) => e.choices?.[0].delta.tool_calls)?.choices[0].delta.tool_calls[0];
  assert.equal(call.function.name, "createDnsZone");
  assert.equal(call.id, "call_3", "numbered from the first given");
  assert.deepEqual(JSON.parse(call.function.arguments), { body: { spec: { name: "example.net" } } });
  assert.equal(calls.at(-2).choices[0].finish_reason, "tool_calls");
});

test("the scripted provider answers each round with its script's next step", async () => {
  const provider = await scriptedProvider(
    [
      { toolCalls: [{ name: "find_tools", arguments: { query: "DNS zone" } }] },
      { toolCalls: [{ name: "search_docs", arguments: { query: "zones" } }] },
      (request) => ({ text: `You offered ${request.tools?.length ?? 0} tools.` }),
    ],
    ["scripted-model", "other-model"],
  );
  try {
    assert.match(provider.baseURL, /^http:\/\/127\.0\.0\.1:\d+\/v1$/);
    const models = await get(provider.baseURL, "/v1/models");
    assert.deepEqual(
      JSON.parse(models.body).data.map((m) => m.id),
      ["scripted-model", "other-model"],
    );
    const ask = (messages) =>
      get(provider.baseURL, "/v1/chat/completions", "POST", JSON.stringify({ model: "scripted-model", stream: true, messages, tools: [{ function: { name: "find_tools" } }] }));
    /** The tool call an answer streams. */
    const called = (answer) => events(answer.body).find((e) => e.choices?.[0].delta.tool_calls)?.choices[0].delta.tool_calls[0];
    const user = { role: "user", content: "Add a zone" };
    const first = await ask([user]);
    assert.equal(first.status, 200);
    assert.equal(first.headers["content-type"], "text/event-stream");
    assert.equal(called(first).function.name, "find_tools");
    const found = [
      { role: "assistant", tool_calls: [{ id: called(first).id, function: { name: "find_tools", arguments: "{}" } }] },
      { role: "tool", tool_call_id: called(first).id, content: "found" },
    ];
    const second = await ask([user, ...found]);
    assert.equal(called(second).function.name, "search_docs");
    // The panel matches each result to its call by the ID, so no two calls share one.
    assert.notEqual(called(second).id, called(first).id);
    const third = await ask([
      user,
      ...found,
      { role: "assistant", tool_calls: [{ id: called(second).id, function: { name: "search_docs", arguments: "{}" } }] },
      { role: "tool", tool_call_id: called(second).id, content: "nothing" },
    ]);
    const said = events(third.body)
      .slice(0, -1)
      .map((e) => e.choices[0].delta.content ?? "")
      .join("");
    assert.equal(said, "You offered 1 tools.");
    assert.equal(provider.requests.length, 3);
    assert.equal((await get(provider.baseURL, "/v1/embeddings", "POST", "{}")).status, 404);
    assert.equal((await get(provider.baseURL, "/v1/chat/completions", "POST", "not json")).status, 400);
    assert.equal(provider.requests.length, 3);
  } finally {
    await provider.close();
  }
});

test("the receiver keeps what it is sent", async () => {
  const hooks = await receiver();
  try {
    const answer = await get(hooks.url, "/hooks/deploys?x=1", "POST", '{"event":"deployed"}');
    assert.equal(answer.status, 204);
    assert.equal(hooks.received.length, 1);
    assert.equal(hooks.received[0].method, "POST");
    assert.equal(hooks.received[0].path, "/hooks/deploys");
    assert.equal(hooks.received[0].body, '{"event":"deployed"}');
  } finally {
    await hooks.close();
  }
});

test("the catalog is served from its directory, and nothing outside it", async () => {
  const work = mkdtempSync(path.join(tmpdir(), "journeys-"));
  try {
    const dir = path.join(work, "catalog");
    mkdirSync(path.join(dir, "apps"), { recursive: true });
    writeFileSync(path.join(dir, "index.json"), '{"items":[]}');
    writeFileSync(path.join(dir, "apps", "logo.svg"), "<svg/>");
    writeFileSync(path.join(work, "catalog.key"), "private");
    const served = await serveCatalog(dir);
    try {
      const index = await get(served.url, "/index.json");
      assert.equal(index.status, 200);
      assert.equal(index.headers["content-type"], "application/json");
      assert.equal(index.body, '{"items":[]}');
      assert.equal((await get(served.url, "/apps/logo.svg")).headers["content-type"], "image/svg+xml");
      for (const outside of ["/../catalog.key", "/%2e%2e/catalog.key", "/apps/..%2f..%2fcatalog.key"]) {
        assert.equal((await get(served.url, outside)).status, 404, outside);
      }
      assert.equal((await get(served.url, "/missing.json")).status, 404);
      assert.equal((await get(served.url, "/apps")).status, 404, "a directory");
      assert.equal((await get(served.url, "/index.json", "POST", "{}")).status, 404);
    } finally {
      await served.close();
    }
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("each worker's panel listens on a port of its own", () => {
  assert.equal(panelAddress(0, {}), "127.0.0.1:7370");
  assert.equal(panelAddress(3, {}), "127.0.0.1:7373");
  assert.equal(panelAddress(1, { RACKSAIL_E2E_JOURNEY_PORT: "7603" }), "127.0.0.1:7604");
  for (const port of ["", "x", "0", "-1", "7603.5"]) {
    assert.throws(() => panelAddress(0, { RACKSAIL_E2E_JOURNEY_PORT: port }), /isn't a port/, port);
  }
  assert.throws(() => panelAddress(1, { RACKSAIL_E2E_JOURNEY_PORT: "65535" }), /isn't a port/);
});

test("a journey's panel starts afresh, on its own addresses", () => {
  const base = { addr: "127.0.0.1:7370", data: "/repo/.dev-e2e-journey-0", edgeHTTP: "127.0.0.1:40001", edgeHTTPS: "127.0.0.1:40002" };
  assert.deepEqual(panelArguments({ ...base, signIn: false }), [
    "dev",
    "--fresh",
    "--addr",
    "127.0.0.1:7370",
    "--edge-http",
    "127.0.0.1:40001",
    "--edge-https",
    "127.0.0.1:40002",
    "--data",
    "/repo/.dev-e2e-journey-0",
  ]);
  const signIn = panelArguments({ ...base, signIn: true, downloads: "/work/downloads" });
  assert.deepEqual(signIn.slice(-3), ["--sign-in", "--downloads", "/work/downloads"]);
});
