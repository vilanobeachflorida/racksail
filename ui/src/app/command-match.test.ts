import { describe, expect, it } from "vitest";
import {
  askRank,
  foundFloor,
  type Matchable,
  matchScore,
  type Rankable,
  rankSections,
  wordsOf,
} from "./command-match";

interface Section {
  key: string;
  entries: Rankable[];
  last?: Rankable;
}

// The groups of the bar in their order, with entries that matched the
// letters of what was typed scattered through them before.
const bar: Section[] = [
  {
    key: "navigation",
    entries: [
      { label: "Home" },
      { label: "Installed", detail: "Marketplace" },
      { label: "Customers", detail: "Hosting business" },
      { label: "IP addresses", detail: "Network" },
      { label: "Failover providers", detail: "Network" },
      { label: "Disks", detail: "Storage" },
      { label: "Compose stacks", detail: "Containers" },
      { label: "Backups", detail: "Backups" },
    ],
  },
  {
    key: "people",
    entries: [
      { label: "Users", keywords: ["people", "user", "members"] },
      { label: "Roles and permissions", keywords: ["permissions", "matrix", "role"] },
      { label: "Audit log", keywords: ["audit", "log", "who did what", "history"] },
      { label: "Add a user", keywords: ["new user", "invite", "people"] },
    ],
  },
  {
    key: "actions",
    entries: [
      { label: "Add a catalog", keywords: ["marketplace", "repository"] },
      { label: "Run a capacity test", keywords: ["load", "benchmark"] },
      { label: "Keep or undo a network change", keywords: ["rollback", "network"] },
      { label: "Check mail deliverability", keywords: ["spf", "dkim", "dmarc"] },
      { label: "Add a site", keywords: ["website", "domain"] },
      { label: "Add a backup destination", keywords: ["offsite", "s3"] },
    ],
  },
  {
    key: "settings",
    entries: [
      { label: "Settings" },
      { label: "Appearance" },
      { label: "Profile" },
      { label: "DNS settings" },
      { label: "Performance profiles" },
      { label: "Sign-in settings" },
      { label: "Use dark mode" },
      { label: "Use light mode" },
      { label: "Turn high contrast on" },
    ],
  },
];

/** The labels the bar shows for what was typed, in its order. */
function shown(query: string, sections: Section[] = bar): string[] {
  return rankSections(query, sections).flatMap((s) => [
    ...s.entries.map((e) => e.label),
    ...(s.last ? [s.last.label] : []),
  ]);
}

describe("matching what was typed", () => {
  it("matches words, never letters scattered through a label", () => {
    expect(shown("dark")).toEqual(["Use dark mode"]);
    expect(shown("light")).toEqual(["Use light mode"]);
    for (const label of ["Installed", "IP addresses", "Failover providers", "Add a catalog"]) {
      expect(matchScore("dark", { label })).toBeNull();
    }
    expect(matchScore("drk", { label: "Use dark mode" })).toBeNull();
  });

  it("needs every word typed", () => {
    expect(matchScore("add site", { label: "Add a site" })).not.toBeNull();
    expect(matchScore("add site", { label: "Add a user" })).toBeNull();
  });

  it("takes the start of a word, and from three letters what's inside one", () => {
    expect(matchScore("app", { label: "Appearance" })).not.toBeNull();
    expect(matchScore("ear", { label: "Appearance" })).not.toBeNull();
    expect(matchScore("ea", { label: "Appearance" })).toBeNull();
  });

  it("takes a word for its plural and a plural for its word", () => {
    for (const [typed, label] of [
      ["backup", "Backups"],
      ["sites", "Add a site"],
      ["mailboxes", "New mailbox"],
      ["policies", "Sign-in policy"],
      ["address", "IP addresses"],
    ] as const) {
      expect(matchScore(typed, { label }), `${typed} for ${label}`).not.toBeNull();
    }
    // As much as the word itself.
    expect(matchScore("backup", { label: "Backups" })).toBe(
      matchScore("backups", { label: "Backups" }),
    );
  });

  it("ignores case, accents, apostrophes and hyphens", () => {
    expect(matchScore("RESUME", { label: "Résumé" })).not.toBeNull();
    expect(matchScore("doesnt", { label: "Why it doesn't work" })).not.toBeNull();
    expect(matchScore("signin", { label: "Sign-in settings" })).not.toBeNull();
    expect(matchScore("sign in", { label: "Sign-in settings" })).not.toBeNull();
    expect(wordsOf("Wake-on-LAN, you're up")).toEqual(["wake", "on", "lan", "youre", "up"]);
  });

  it("finds one character inside a label in a script that doesn't separate words", () => {
    expect(matchScore("站", { label: "添加站点" })).not.toBeNull();
    expect(matchScore("s", { label: "Add a user" })).toBeNull();
  });

  it("counts the label most, then what shows beside it, then the other words", () => {
    const label = matchScore("network", { label: "Network" }) ?? 0;
    const detail = matchScore("network", { label: "IP addresses", detail: "Network" }) ?? 0;
    const keyword = matchScore("network", { label: "Show routing", keywords: ["network"] }) ?? 0;
    expect(label).toBeGreaterThan(detail);
    expect(detail).toBeGreaterThan(keyword);
    expect(keyword).toBeGreaterThan(0);
  });

  it("matches nothing for what has no words", () => {
    const item: Matchable = { label: "Settings" };
    expect(matchScore("", item)).toBeNull();
    expect(matchScore(" - ", item)).toBeNull();
  });
});

describe("ranking the bar", () => {
  it.each([
    ["dark", "Use dark mode"],
    ["light", "Use light mode"],
    ["contrast", "Turn high contrast on"],
    ["add site", "Add a site"],
    ["Add a site", "Add a site"],
    ["settings", "Settings"],
    ["appearance", "Appearance"],
    ["profile", "Profile"],
    ["backup", "Backups"],
    ["user", "Users"],
    ["invite", "Add a user"],
    ["who did what", "Audit log"],
  ])("puts what %s names first", (typed, first) => {
    expect(shown(typed)[0]).toBe(first);
  });

  it("puts a label that is what was typed before one that only holds it", () => {
    expect(shown("settings")).toEqual(["Settings", "DNS settings", "Sign-in settings"]);
    expect(shown("profile")).toEqual(["Profile", "Performance profiles"]);
  });

  it("orders the groups by their best entries, and keeps their order where they tie", () => {
    expect(rankSections("add", bar).map((s) => s.key)).toEqual(["people", "actions", "navigation"]);
    expect(shown("add")).toEqual([
      "Add a user",
      "Add a catalog",
      "Add a site",
      "Add a backup destination",
      "IP addresses",
    ]);
  });

  it("shows every group as it comes while nothing is typed, but those with nothing", () => {
    const sections = [...bar, { key: "recent", entries: [] }];
    expect(rankSections("", sections)).toEqual(bar);
    expect(rankSections("   ", sections)).toEqual(bar);
  });

  it("asks the assistant below a command a word typed names, and above weaker matches", () => {
    const ask: Section = { key: "assistant", entries: [{ label: "Ask: …", rank: askRank }] };
    const sections = [ask, ...bar];
    expect(shown("dark", sections)).toEqual(["Use dark mode", "Ask: …"]);
    expect(shown("invite", sections)).toEqual(["Add a user", "Ask: …"]);
    // Only the start of a word beside the label, or of another it's known by.
    expect(shown("market", sections)).toEqual(["Ask: …", "Installed", "Add a catalog"]);
    expect(shown("why is the mail slow", sections)).toEqual(["Ask: …"]);
  });

  it("shows what the search found whatever was typed, after what matches, with its last entry", () => {
    const found: Section = {
      key: "found",
      entries: [
        { label: "blog.example.com", floor: foundFloor },
        { label: "dark.example.com", floor: foundFloor },
      ],
      last: { label: "See every result" },
    };
    expect(shown("dark", [found, ...bar])).toEqual([
      "dark.example.com",
      "blog.example.com",
      "See every result",
      "Use dark mode",
    ]);
    expect(shown("10.0.0.1", [found, ...bar])).toEqual([
      "blog.example.com",
      "dark.example.com",
      "See every result",
    ]);
    expect(
      shown("zzz", [{ key: "found", entries: [], last: { label: "See every result" } }]),
    ).toEqual(["See every result"]);
  });
});
