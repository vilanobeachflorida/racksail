import { createIntl } from "react-intl";
import { describe, expect, it } from "vitest";
import { kinds } from "@/test/spec-api";
import type { Kind, Resource } from "./kinds";
import { kindColumns } from "./list";

describe("a kind's columns", () => {
  // A kind the binary has, with a column that lists choices.
  const site = kinds.find((k) => k.name === "web.site") as Kind;
  const kind: Kind = { ...site, ui: { ...site.ui, columns: [{ field: "spec.protocols" }] } };
  const schemas = {
    spec: {
      type: "object",
      properties: {
        protocols: { type: "array", items: { type: "string", enum: ["http2", "http3"] } },
      },
    },
  };
  const intl = createIntl({
    locale: "de",
    messages: {
      "web.kinds.site.values.protocols.http2": "Zweite Fassung",
      "web.kinds.site.values.protocols.http3": "Dritte Fassung",
    },
  });
  const resource = {
    id: "site_1",
    kind: "web.site",
    spec: { protocols: ["http2", "http3"] },
  } as unknown as Resource;

  it("filter and sort a list of choices by the names its cells show", () => {
    const [, protocols] = kindColumns(intl, kind, [kind], schemas, [], () => null);
    expect(protocols?.value?.(resource)).toBe("Zweite Fassung, Dritte Fassung");
    expect(protocols?.filter).toBe("text");
  });
});
