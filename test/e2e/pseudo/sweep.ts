// How the pseudo-locale suite finds text that skipped the message catalogs.
// In en-XA every message is bracketed and its letters accented, as
// pseudo.mjs writes it, so Latin words outside the brackets came from
// somewhere else: the server's data, which the panel shows as it is, the
// browser's Intl, which writes units, relative times, lists and dates in
// the locale's own words, or the code, which is what the suite looks for.
// The UI's tests find the same in jsdom with ui/src/test/pseudo.ts.
//
// readPage and intlWords run in the page, so each holds all it uses.

/** A run of text on the page, in document order. */
export interface PageText {
  text: string;
  /** Whether it shows; hidden text still opens and closes messages. */
  visible: boolean;
}

/** An attribute people read or hear, such as a label or a tooltip. */
export interface PageLabel {
  name: string;
  value: string;
}

/** What the suite reads off a page. */
export interface PageReading {
  texts: PageText[];
  labels: PageLabel[];
  /** The language the page is in, as its root element says. */
  locale: string;
}

/**
 * Reads the page's text and labels, leaving out code, keys, dates and what
 * is marked translate="no", which are the same in every language, a text
 * area's text, which is the value being edited, and the native select a
 * form's select keeps hidden from everyone, which holds its items' text
 * without their markup.
 */
export function readPage(): PageReading {
  const skipped =
    "style, script, noscript, template, time, textarea, code, pre, kbd, samp, [translate='no'], select[aria-hidden='true']";
  const texts: PageText[] = [];
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT, {
    acceptNode: (node) =>
      node.parentElement?.closest(skipped) ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_ACCEPT,
  });
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    texts.push({ text: node.textContent ?? "", visible: node.parentElement?.checkVisibility() ?? false });
  }
  const labels: PageLabel[] = [];
  const names = ["aria-label", "title", "placeholder", "alt"];
  for (const element of document.body.querySelectorAll("[aria-label], [title], [placeholder], [alt]")) {
    if (element.closest(skipped)) {
      continue;
    }
    for (const name of names) {
      const value = element.getAttribute(name);
      if (value) {
        labels.push({ name, value });
      }
    }
  }
  return { texts, labels, locale: document.documentElement.lang };
}

/**
 * The words the browser's Intl writes in a locale for what the panel
 * formats with it: sizes, rates and durations in units, how long ago
 * something happened, lists, dates and times with their month, weekday,
 * day period and time zone names, and the names of the regions whose codes
 * are given. The browser translates them, not the catalogs.
 */
export function intlWords([locale, regions]: [string, string[]]): string[] {
  const words = new Set<string>();
  const add = (text: string) => {
    for (const word of text.match(/[A-Za-z]+/g) ?? []) {
      words.add(word);
    }
  };
  const sizes = ["bit", "byte", "kilobit", "kilobyte", "megabit", "megabyte", "gigabit", "gigabyte", "terabit", "terabyte", "petabyte"];
  const times = ["millisecond", "second", "minute", "hour", "day", "week", "month", "year"];
  for (const unit of [...sizes, ...sizes.map((size) => `${size}-per-second`), ...times, "percent"]) {
    for (const unitDisplay of ["long", "short", "narrow"] as const) {
      const format = new Intl.NumberFormat(locale, { style: "unit", unit, unitDisplay });
      for (const amount of [0, 1, 1.5, 2, 20]) {
        add(format.format(amount));
      }
    }
  }
  for (const numeric of ["always", "auto"] as const) {
    for (const style of ["long", "short", "narrow"] as const) {
      const format = new Intl.RelativeTimeFormat(locale, { numeric, style });
      for (const unit of ["second", "minute", "hour", "day", "week", "month", "quarter", "year"] as const) {
        for (const amount of [-20, -2, -1, 0, 1, 2, 20]) {
          add(format.format(amount, unit));
        }
      }
    }
  }
  for (const type of ["conjunction", "disjunction", "unit"] as const) {
    for (const style of ["long", "short", "narrow"] as const) {
      add(new Intl.ListFormat(locale, { type, style }).format(["1", "2", "3"]));
    }
  }
  // A moment in every month and on every weekday, mornings and afternoons.
  const moments = Array.from({ length: 14 }, (_, i) => new Date(2026, i % 12, 1 + i, i % 2 === 0 ? 9 : 15, 30));
  const dates: Intl.DateTimeFormatOptions[] = [
    ...(["full", "long", "medium", "short"] as const).map((style) => ({ dateStyle: style, timeStyle: style })),
    { month: "long" },
    { month: "short" },
    { weekday: "long" },
    { weekday: "short" },
    { hour: "numeric", hour12: true },
    ...(["short", "long", "shortOffset", "longOffset", "shortGeneric", "longGeneric"] as const).map((timeZoneName) => ({ timeZoneName })),
  ];
  for (const options of dates) {
    const format = new Intl.DateTimeFormat(locale, options);
    for (const moment of moments) {
      add(format.format(moment));
    }
  }
  const regionNames = new Intl.DisplayNames([locale], { type: "region" });
  for (const code of regions.filter((region) => /^[A-Z]{2}$/.test(region))) {
    add(regionNames.of(code) ?? "");
  }
  return [...words];
}

/** The text outside messages' brackets, given how deep in them it starts, and how deep it ends. */
export function outsideMessages(text: string, depth: number): { outside: string; depth: number } {
  let outside = "";
  let level = depth;
  for (const ch of text) {
    if (ch === "[") {
      level++;
    } else if (ch === "]") {
      level = Math.max(0, level - 1);
    } else if (level === 0) {
      outside += ch;
    }
  }
  return { outside, depth: level };
}

/**
 * The text and labels of a page that no catalog wrote: those with Latin
 * words outside every message's brackets once the server's data and the
 * browser's own words are taken out. Data comes out first, as it can hold
 * brackets of its own, such as a log line's. A message can span several
 * runs of text, around a link or bold words, so brackets carry from one
 * run to the next; a label stands alone. A label that is a color's hex
 * code, as a swatch's title is, is data.
 */
export function untranslated(page: PageReading, data: readonly string[], words: readonly string[]): string[] {
  // Data longest first, so a value inside another goes with it.
  const values = data.filter((d) => /[A-Za-z]{2,}/.test(d)).sort((a, b) => b.length - a.length);
  const withoutData = (text: string) => values.reduce((t, d) => t.split(d).join(" "), text);
  const known = new Set(words);
  const written = (outside: string) => (outside.match(/[A-Za-z]{2,}/g) ?? []).some((word) => !known.has(word));
  const found = new Set<string>();
  let depth = 0;
  for (const { text, visible } of page.texts) {
    const read = outsideMessages(withoutData(text), depth);
    depth = read.depth;
    if (visible && written(read.outside)) {
      found.add(text.trim());
    }
  }
  for (const { name, value } of page.labels) {
    if (!/^#[0-9A-Fa-f]{3,8}$/.test(value.trim()) && written(outsideMessages(withoutData(value), 0).outside)) {
      found.add(`${name}="${value}"`);
    }
  }
  return [...found];
}
