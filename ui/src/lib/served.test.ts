import { describe, expect, it } from "vitest";
import { servedAt } from "./served";

describe("the address of what the edge serves", () => {
  it("is its own, or its port where the person reached the panel", () => {
    expect(servedAt({ url: "https://media.example.com/" })).toBe("https://media.example.com/");
    expect(servedAt({ port: 62000 })).toBe("https://localhost:62000/");
    expect(servedAt({ port: 62000, path: "/web/" })).toBe("https://localhost:62000/web/");
  });

  it("is nothing while the edge serves nothing", () => {
    expect(servedAt({})).toBeUndefined();
    expect(servedAt({ path: "/web/" })).toBeUndefined();
    expect(servedAt(null)).toBeUndefined();
    expect(servedAt(undefined)).toBeUndefined();
  });
});
