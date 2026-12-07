import type { PseudoLocale } from "@/lib/pseudo-locales";

/**
 * Finds text that didn't come from the message catalogs. Under the en-XA
 * pseudo-locale every message is bracketed and its letters accented, and
 * under ar-XB it's marked to read right to left, so with test data written
 * in another script (these tests use Greek), Latin letters or separators
 * outside a message, or punctuation that joins two messages, were written
 * into the code.
 */

// Where a message starts and ends in each pseudo-locale.
const marks: Record<PseudoLocale, { open: string; close: string }> = {
  "en-XA": { open: "[", close: "]" },
  "ar-XB": { open: "\u202E", close: "\u202C" },
};

// What data and formatting may put outside a message: Greek test data,
// digits, spaces, the punctuation of numbers, paths and addresses, and
// symbols drawn in place of icons, such as a diff's + and ~ or a close
// button's ×, and the marks that keep text of one direction apart from
// the other's. Words, and separators such as · or →, belong in messages,
// where translators can change them.
const allowedOutside = /^[\s\d.,:/_\-+%#@()=$✓✗!~−×›⌄\u200e\u200f\u2066-\u2069\p{Script=Greek}]*$/u;

// A key cap on its own, such as the K of Ctrl K.
const keyCap = /^\s*[A-Z0-9⌘⇧⌥?.]\s*$/;

// Values that are data in attributes, such as color swatches' titles.
const dataAttribute = /^(#[0-9A-Fa-f]{6,8}|[\s\d.,:/_\-+%#@()=\p{Script=Greek}]*)$/u;

const textAttributes = [
  "aria-label",
  "aria-description",
  "aria-roledescription",
  "aria-valuetext",
  "title",
  "placeholder",
  "alt",
];

// Dates and times come from the browser's Intl, in the locale's words, a
// text area's text is the value being edited, and code, keys and what's
// marked translate="no", such as a domain, a path, a record type or an
// example address, are values rather than language, to the browser suite
// and the browser's own translation alike.
const skipped =
  "style, script, noscript, template, time, textarea, code, pre, kbd, samp, [translate='no']";

// The select Radix hides in a form for autofill repeats its items' text
// in options without the items' marks, so an option is a value when it
// shows its own value, as a record type does, or when its item, on screen
// in the open select or as the chosen one in the select's trigger, marks
// it as one. Its other options are checked as text, so a word written into
// the code shows even while its select is closed.
const hiddenOption = "select[aria-hidden='true'] option";

function shownAsValues(root: Element): Set<string> {
  const values = new Set<string>();
  for (const marked of root.querySelectorAll(
    "[role='option'] [translate='no'], [role='combobox'] [translate='no']",
  )) {
    const item = marked.closest("[role='option'], [role='combobox']");
    values.add((item?.textContent ?? "").trim());
  }
  return values;
}

function isValueOption(option: HTMLOptionElement, values: ReadonlySet<string>): boolean {
  const text = (option.textContent ?? "").trim();
  // An option without a value attribute has its text as its value.
  return text.toLowerCase() === option.value.toLowerCase() || values.has(text);
}

// A dash alone in its element stands for a value there isn't, as in a
// list of facts; it joins nothing.
const noValue = /^[–—]$/;

// Where a select shows a choice: an option, open or hidden for autofill,
// and the chosen one in its trigger.
const choice = "[role='option'], [role='combobox'], option";

/** Whether text is all of a choice a select shows, and one of choices. */
function isChoice(node: Node, text: string, choices: readonly string[]): boolean {
  const shown = text.trim();
  const item = node.parentElement?.closest(choice);
  return item?.textContent?.trim() === shown && choices.includes(shown);
}

// Punctuation that joins two messages, as in "[Jobs], [2 running]". The
// punctuation of numbers is allowed outside messages, so a separator
// written into the code shows only as what stands between two of them.
const separator = /[,:;·|–—]/;
const onlySeparators = /^[\s,:;·|–—]*$/;

interface Reading {
  depth: number;
  // What's outside messages since the last one ended, while it may still
  // be joining it to the next, and where it is.
  gap: string | null;
  where: string;
}

interface Join {
  text: string;
  where: string;
}

/**
 * What of text is outside messages: all of it, and each stretch between
 * them, such as a size the browser formats between a model's name and a
 * list's words.
 */
function outsideMessages(
  text: string,
  reading: Reading,
  where: string,
  { open, close }: { open: string; close: string },
): { outside: string; stretches: string[]; joins: Join[]; reading: Reading } {
  let outside = "";
  const stretches = [""];
  const joins: Join[] = [];
  let { depth, gap, where: gapWhere } = reading;
  for (const ch of text) {
    if (ch === open) {
      if (depth === 0 && gap !== null && separator.test(gap)) {
        joins.push({ text: gap.trim(), where: gapWhere });
      }
      depth++;
      gap = null;
    } else if (ch === close) {
      depth = Math.max(0, depth - 1);
      if (depth === 0) {
        gap = "";
        stretches.push("");
      }
    } else if (depth === 0) {
      outside += ch;
      stretches[stretches.length - 1] += ch;
      if (gap === "") {
        gapWhere = where;
      }
      gap = gap !== null && onlySeparators.test(gap + ch) ? gap + ch : null;
    }
  }
  return { outside, stretches, joins, reading: { depth, gap, where: gapWhere } };
}

/**
 * Text and labels under root that aren't from a message in the
 * pseudo-locale, one entry each. formatted lists what the browser's Intl
 * writes in the locale, such as sizes and dates, which isn't the catalogs'
 * to translate. choices lists its words that pass only as all of a choice
 * a select shows, such as the names of units a form offers: anywhere else
 * such a word was written into the code.
 */
export function untranslatedText(
  root: Element = document.body,
  formatted: readonly string[] = [],
  locale: PseudoLocale = "en-XA",
  choices: readonly string[] = [],
): string[] {
  const problems: string[] = [];
  const values = shownAsValues(root);
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT, {
    acceptNode: (node) => {
      const parent = node.parentElement;
      const option = parent?.closest<HTMLOptionElement>(hiddenOption);
      return parent?.closest(skipped) || (option && isValueOption(option, values))
        ? NodeFilter.FILTER_REJECT
        : NodeFilter.FILTER_ACCEPT;
    },
  });
  let reading: Reading = { depth: 0, gap: null, where: "" };
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    const text = node.textContent ?? "";
    const where = `<${node.parentElement?.tagName.toLowerCase()}>`;
    if (
      (noValue.test(text) && node.parentElement?.textContent === text) ||
      isChoice(node, text, choices)
    ) {
      reading = { ...reading, gap: null };
      continue;
    }
    const result = outsideMessages(text, reading, where, marks[locale]);
    reading = result.reading;
    for (const join of result.joins) {
      problems.push(`${JSON.stringify(join.text)} joins two messages in ${join.where}`);
    }
    // A value the browser formats is its own when it's all of a stretch
    // between messages, or all of the text.
    const unformatted = result.stretches
      .filter((stretch) => !formatted.includes(stretch.trim()))
      .join("");
    if (
      !allowedOutside.test(unformatted) &&
      !keyCap.test(text) &&
      !formatted.includes(text.trim())
    ) {
      problems.push(`text ${JSON.stringify(result.outside.trim())} in ${where}`);
    }
  }
  for (const element of root.querySelectorAll("*")) {
    if (element.closest(skipped)) {
      continue;
    }
    for (const name of textAttributes) {
      const value = element.getAttribute(name);
      if (value === null || dataAttribute.test(value)) {
        continue;
      }
      const { outside, joins } = outsideMessages(
        value,
        { depth: 0, gap: null, where: "" },
        "",
        marks[locale],
      );
      if (!allowedOutside.test(outside) || joins.length > 0) {
        problems.push(`${name}=${JSON.stringify(value)} on <${element.tagName.toLowerCase()}>`);
      }
    }
  }
  return problems;
}
