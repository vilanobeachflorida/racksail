import { createIntl } from "react-intl";
import { describe, expect, it } from "vitest";
import type { DnsRecord, Finding, Zone } from "./api";
import screens from "./messages/screens/en.json";
import {
  classlessBlock,
  classlessZone,
  compareRecords,
  type DraftRecord,
  draftOf,
  fillTemplate,
  findingsByRow,
  findingText,
  fqdn,
  hasRecord,
  isReverseZone,
  lintCodes,
  lintInput,
  newTSIGKey,
  parseDS,
  pendingCounts,
  readTemplate,
  recordChanges,
  relativeName,
  splitList,
  templateInputValid,
  templateRecords,
  templateRows,
  validBlock,
  validZoneName,
  withTTL,
  zoneHealth,
  zoneTTL,
} from "./model";

const zone = {
  id: "zone_01jq0000000000000000000001",
  scope: { level: "account", id: "acct_01jq0000000000000000000001" },
} as Pick<Zone, "id" | "scope">;

function record(id: string, spec: Partial<DnsRecord["spec"]>, labels?: Record<string, string>) {
  return {
    id,
    kind: "dns.record",
    revision: 3,
    generation: 1,
    scope: zone.scope,
    createdAt: "2026-10-01T10:00:00Z",
    updatedAt: "2026-10-01T10:00:00Z",
    spec: { zone: zone.id, name: "@", type: "A", value: "203.0.113.10", ...spec },
    ...(labels ? { labels } : {}),
  } as DnsRecord;
}

describe("names", () => {
  it("are kept relative to the zone, in small letters and without the final dot", () => {
    expect(relativeName("WWW.Example.COM.", "example.com")).toBe("www");
    expect(relativeName("example.com", "example.com")).toBe("@");
    expect(relativeName("", "example.com")).toBe("@");
    expect(relativeName(" mail ", "example.com")).toBe("mail");
    expect(relativeName("_dmarc.mail", "example.com")).toBe("_dmarc.mail");
    expect(fqdn("@", "example.com")).toBe("example.com");
    expect(fqdn("www", "example.com")).toBe("www.example.com");
  });

  it("tell zones and address blocks apart", () => {
    expect(validZoneName("example.com")).toBe(true);
    expect(validZoneName("Example.COM.")).toBe(true);
    expect(validZoneName("113.0.203.in-addr.arpa")).toBe(true);
    expect(validZoneName("localhost")).toBe(false);
    expect(validZoneName("bad..example.com")).toBe(false);
    expect(validZoneName("-bad.example.com")).toBe(false);
    expect(isReverseZone("113.0.203.in-addr.arpa")).toBe(true);
    expect(isReverseZone("8.b.d.0.1.0.0.2.ip6.arpa")).toBe(true);
    expect(isReverseZone("example.com")).toBe(false);
    expect(validBlock("203.0.113.0/24")).toBe(true);
    expect(validBlock("10.0.0.0/8")).toBe(true);
    expect(validBlock("203.0.113.0/23")).toBe(false);
    expect(validBlock("2001:db8::/48")).toBe(true);
    expect(validBlock("2001:db8::/47")).toBe(false);
    expect(validBlock("203.0.113.0")).toBe(false);
    // Blocks smaller than a /24 get a classless zone, from where they start.
    expect(validBlock("203.0.113.8/29")).toBe(true);
    expect(validBlock("203.0.113.9/29")).toBe(false);
    expect(validBlock("203.0.113.9/32")).toBe(true);
    expect(classlessBlock("203.0.113.8/29")).toBe(true);
    expect(classlessBlock("203.0.113.0/24")).toBe(false);
    expect(classlessBlock("2001:db8::/124")).toBe(false);
    expect(classlessZone("203.0.113.8/29")).toBe("8-29.113.0.203.in-addr.arpa");
  });

  it("split lists typed one per line or with commas", () => {
    expect(splitList("ns1.example.net\n ns2.example.net, ns3.example.net,,")).toEqual([
      "ns1.example.net",
      "ns2.example.net",
      "ns3.example.net",
    ]);
  });
});

describe("the record editor's rows", () => {
  const saved = [
    record("rec_www", { name: "www", type: "CNAME", value: "example.com" }),
    record("rec_apex", { name: "@", type: "A", value: "203.0.113.10" }),
    record("rec_mx", { name: "@", type: "MX", value: "10 mail.example.com", ttl: 300 }),
    record(
      "rec_site",
      { name: "shop", type: "A", value: "203.0.113.20" },
      {
        "racksail.com/owner": "site_01jq0000000000000000000001",
      },
    ),
  ];

  it("list the zone's own name first, then names from the zone down", () => {
    const rows = draftOf(saved);
    expect(rows.map((r) => `${r.name} ${r.type}`)).toEqual(["@ A", "@ MX", "shop A", "www CNAME"]);
    expect(rows.find((r) => r.name === "shop")?.owner).toBe("site_01jq0000000000000000000001");
    expect(rows.find((r) => r.type === "MX")?.ttl).toBe(300);
    expect(
      compareRecords(
        { name: "mail", type: "A", value: "" },
        { name: "_dmarc.mail", type: "TXT", value: "" },
      ),
    ).toBeLessThan(0);
  });

  it("become one change set of what was added, changed and deleted", () => {
    const rows: DraftRecord[] = draftOf(saved).map((r) => {
      if (r.id === "rec_www") {
        return { ...r, value: "lb.example.net" };
      }
      if (r.id === "rec_mx") {
        return { ...r, deleted: true };
      }
      return r;
    });
    rows.unshift({ key: "new:1", name: "mail", type: "A", value: " 203.0.113.25 " });
    rows.unshift({ key: "new:2", name: "gone", type: "A", value: "203.0.113.26", deleted: true });
    expect(pendingCounts(saved, rows)).toEqual({ added: 1, changed: 1, deleted: 1, total: 3 });
    // Deletes come first and creates last, so what a row replaces is gone
    // when the row is checked.
    expect(recordChanges(zone, saved, rows)).toEqual([
      { op: "delete", kind: "dns.record", id: "rec_mx", revision: 3 },
      {
        op: "update",
        kind: "dns.record",
        id: "rec_www",
        revision: 3,
        spec: { zone: zone.id, name: "www", type: "CNAME", value: "lb.example.net" },
      },
      {
        op: "create",
        kind: "dns.record",
        scope: zone.scope,
        spec: { zone: zone.id, name: "mail", type: "A", value: "203.0.113.25" },
      },
    ]);
  });

  it("change nothing while they say what the saved records say", () => {
    const rows = draftOf(saved);
    expect(pendingCounts(saved, rows).total).toBe(0);
    expect(recordChanges(zone, saved, rows)).toEqual([]);
    const ttl = rows.map((r) => (r.id === "rec_mx" ? withTTL(r, undefined) : r));
    expect(pendingCounts(saved, ttl).changed).toBe(1);
    expect(withTTL(rows[0] as DraftRecord, 60).ttl).toBe(60);
  });

  it("take the zone's TTL, or the server's default it reports", () => {
    expect(
      zoneTTL({ spec: { ...zone.spec, ttl: 300 }, status: { ...zone.status, ttl: 7200 } }),
    ).toBe(300);
    expect(
      zoneTTL({ spec: { ...zone.spec, ttl: undefined }, status: { ...zone.status, ttl: 7200 } }),
    ).toBe(7200);
    expect(zoneTTL({ spec: { ...zone.spec, ttl: undefined }, status: undefined })).toBe(3600);
  });

  it("are linted by their keys, the deleted ones left out", () => {
    const rows = draftOf(saved);
    rows.push({ key: "new:3", name: "x", type: "TXT", value: " hi ", deleted: true });
    rows.push({ key: "new:4", name: "y", type: "TXT", value: " hello ", ttl: 60 });
    const input = lintInput(rows);
    expect(input.map((r) => r.key)).toEqual(["rec_apex", "rec_mx", "rec_site", "rec_www", "new:4"]);
    expect(input.at(-1)).toEqual({ key: "new:4", name: "y", type: "TXT", value: "hello", ttl: 60 });
    expect(hasRecord(rows, { name: "www", type: "CNAME", value: "EXAMPLE.COM" })).toBe(true);
    expect(hasRecord(rows, { name: "x", type: "TXT", value: "hi" })).toBe(false);
  });
});

describe("findings", () => {
  const findings: Finding[] = [
    {
      code: "cname_conflict",
      severity: "error",
      record: "rec_www",
      name: "www",
      type: "CNAME",
      message: "A CNAME can't share www with other records.",
    },
    {
      code: "dangling",
      severity: "warning",
      record: "rec_www",
      name: "www",
      type: "CNAME",
      params: { target: "gone.example.com" },
      message: "www points at gone.example.com, which has no records in this zone.",
    },
    {
      code: "ns_no_address",
      severity: "warning",
      name: "ns1",
      params: { nameserver: "ns1.example.com" },
      message:
        "The zone names ns1.example.com as a name server, but it has no address in the zone.",
    },
  ];

  it("are grouped by the row they are about, the zone's apart", () => {
    const found = findingsByRow(findings);
    expect(found.rows.get("rec_www")?.map((f) => f.code)).toEqual(["cname_conflict", "dangling"]);
    expect(found.zone.map((f) => f.code)).toEqual(["ns_no_address"]);
    expect(found.errors).toBe(1);
    expect(found.warnings).toBe(2);
  });

  it("read in the person's language, and in the panel's English for codes without words", () => {
    const intl = createIntl({ locale: "en", messages: screens, onError: () => {} });
    expect(findingText(intl, findings[1] as Finding)).toBe(
      "www points at gone.example.com, which has no records in this zone.",
    );
    expect(
      findingText(intl, { code: "new_code", severity: "warning", name: "@", message: "As sent." }),
    ).toBe("As sent.");
  });

  it("have words for every code the linter knows", () => {
    for (const code of lintCodes) {
      expect(Object.hasOwn(screens, `dns.lint.${code}`), code).toBe(true);
    }
  });
});

/** A recipe's reference to one of its inputs, as recipes write them. */
const ref = (name: string) => `\${inputs.${name}}`;

describe("templates", () => {
  const recipe = {
    format: 1,
    kind: "dns-template",
    inputs: [
      { name: "zone", type: "resource", kind: "dns.zone", label: "Zone", required: true },
      {
        name: "verification",
        type: "string",
        label: "Verification code",
        required: true,
        pattern: "google-site-verification=[A-Za-z0-9_-]+",
      },
      { name: "dkim", type: "string", label: "DKIM key", default: "" },
      {
        name: "region",
        type: "select",
        label: "Region",
        options: [{ value: "eu", label: "Europe" }],
      },
    ],
    resources: [
      {
        name: "mx",
        kind: "dns.record",
        spec: { zone: ref("zone"), name: "@", type: "MX", value: "1 smtp.google.com" },
      },
      {
        name: "verify",
        kind: "dns.record",
        spec: { zone: ref("zone"), name: "@", type: "TXT", value: ref("verification") },
      },
      { name: "other", kind: "web.site", spec: { domains: ["example.com"] } },
    ],
  };

  it("are read for their inputs, the zone's apart, and the records they add", () => {
    const t = readTemplate(recipe);
    expect(t.zoneInput).toBe("zone");
    expect(t.inputs.map((i) => i.name)).toEqual(["verification", "dkim", "region"]);
    expect(t.inputs[2]?.options).toEqual([{ value: "eu", label: "Europe" }]);
    expect(t.records).toEqual([
      { name: "@", type: "MX", value: "1 smtp.google.com" },
      { name: "@", type: "TXT", value: ref("verification") },
    ]);
    expect(readTemplate(null)).toEqual({ zoneInput: null, inputs: [], records: [] });
  });

  it("fill in their inputs and check them against their patterns", () => {
    expect(
      fillTemplate(ref("verification"), { verification: "google-site-verification=abc" }),
    ).toBe("google-site-verification=abc");
    expect(fillTemplate(ref("unknown"), {})).toBe(ref("unknown"));
    const [verification, dkim] = readTemplate(recipe).inputs;
    expect(templateInputValid(verification as never, "google-site-verification=abc")).toBe(true);
    expect(templateInputValid(verification as never, "nope")).toBe(false);
    expect(templateInputValid(verification as never, "")).toBe(false);
    expect(templateInputValid(dkim as never, "")).toBe(true);
  });

  it("of new zones keep their placeholders and leave out empty rows", () => {
    const rows = templateRows([
      { name: "@", type: "A", value: "{ipv4}" },
      { name: "www", type: "CNAME", value: "{zone}", ttl: 300 },
    ]);
    rows.push({ key: "template:new:0", name: "", type: "TXT", value: " " });
    expect(templateRecords(rows)).toEqual([
      { name: "@", type: "A", value: "{ipv4}" },
      { name: "www", type: "CNAME", value: "{zone}", ttl: 300 },
    ]);
  });
});

describe("DS records", () => {
  it("split into the parts registrars ask for", () => {
    expect(parseDS("40001 13 2 2a3f4c5d6e7f 8091")).toEqual({
      keyTag: 40001,
      algorithm: 13,
      digestType: 2,
      digest: "2A3F4C5D6E7F8091",
    });
    expect(parseDS("not a ds")).toBeNull();
    expect(parseDS("1 2 3")).toBeNull();
  });
});

describe("a zone's health", () => {
  const z = (status: Zone["status"], deletedAt?: string) =>
    ({ status, ...(deletedAt ? { deletedAt } : {}) }) as Pick<Zone, "status" | "deletedAt">;
  it("follows its phase and whether a DS record waits", () => {
    expect(zoneHealth(z({ phase: "ready", records: 3 }))).toBe("ok");
    expect(zoneHealth(z({ phase: "failed", records: 3 }))).toBe("error");
    expect(zoneHealth(z({ phase: "degraded", records: 3 }))).toBe("warning");
    expect(
      zoneHealth(z({ phase: "ready", records: 3, dnssec: { signed: true, waiting: true } })),
    ).toBe("warning");
    expect(zoneHealth(z({ phase: "applying", records: 3 }))).toBe("pending");
    expect(zoneHealth(z({ phase: "ready", records: 3 }, "2026-10-01T00:00:00Z"))).toBe("pending");
  });
});

describe("transfer keys", () => {
  it("are random, as long as their algorithm's hash, in base64", () => {
    const decoded = (key: string) => atob(key).length;
    expect(decoded(newTSIGKey("hmac-sha256"))).toBe(32);
    expect(decoded(newTSIGKey("hmac-sha512"))).toBe(64);
    expect(decoded(newTSIGKey("hmac-md5"))).toBe(16);
    expect(newTSIGKey("hmac-sha256")).not.toBe(newTSIGKey("hmac-sha256"));
  });
});
