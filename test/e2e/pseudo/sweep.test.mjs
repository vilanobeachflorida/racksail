// Run with: node --test pseudo/
import assert from "node:assert/strict";
import { test } from "node:test";
import { intlWords, outsideMessages, untranslated } from "./sweep.ts";

const words = intlWords(["en", ["DE"]]);

test("the browser's own words are those it writes for units, times, lists, dates and regions", () => {
  for (const word of ["TB", "kB", "min", "seconds", "ago", "yesterday", "and", "or", "November", "Nov", "Monday", "PM", "Germany"]) {
    assert.ok(words.includes(word), `${word} is one of Intl's words`);
  }
  assert.ok(!words.includes("Settings"));
});

test("brackets carry from one run of text to the next", () => {
  assert.deepEqual(outsideMessages("[Ŝéé ", 0), { outside: "", depth: 1 });
  assert.deepEqual(outsideMessages("example.com", 1), { outside: "", depth: 1 });
  assert.deepEqual(outsideMessages("···] and [Ţĥîš··] too", 1), { outside: " and  too", depth: 0 });
  assert.deepEqual(outsideMessages("[[nested]] here", 0), { outside: " here", depth: 0 });
});

test("only text the code wrote is untranslated", () => {
  const page = {
    locale: "en-XA",
    texts: [
      { text: "[Ŝîţéš··]", visible: true },
      // The browser's Intl writes these in the locale's words.
      { text: "9 TB", visible: true },
      { text: "1 min", visible: true },
      { text: "20 seconds ago", visible: true },
      // A message around data, with a list the browser joined.
      { text: "[Ûšéš ", visible: true },
      { text: "mbstring and intl", visible: true },
      { text: "···]", visible: true },
      // Data, even with brackets of its own, joined by the browser.
      { text: "[warn] example.com and www.example.com", visible: true },
      { text: "Settings", visible: true },
      { text: "Hidden words", visible: false },
    ],
    labels: [
      { name: "aria-label", value: "[Ðéļéţé @ AAAA··]" },
      { name: "aria-label", value: "[Ðéļéţé www CNAME··]" },
      { name: "title", value: "#007CFD" },
      { name: "aria-label", value: "Nov 30, 2026, 3:47 PM" },
      { name: "aria-label", value: "Close" },
    ],
  };
  const data = ["[warn] example.com", "www.example.com", "example.com"];
  assert.deepEqual(untranslated(page, data, words), ["Settings", 'aria-label="Close"']);
});

test("a label stands alone, so brackets don't carry into it", () => {
  const page = {
    locale: "en-XA",
    texts: [{ text: "[Ûñçļöšéð", visible: true }],
    labels: [{ name: "title", value: "Copy" }],
  };
  assert.deepEqual(untranslated(page, [], words), ['title="Copy"']);
});
