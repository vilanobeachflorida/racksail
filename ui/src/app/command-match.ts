import type { ReactNode } from "react";

// What the command bar finds for what someone types, and in which order.
// It matches words, the way people type a command's name: each word typed
// has to be a word of the command, start one or, from three letters, sit
// inside one, so "dark" finds "Use dark mode" and never the letters
// scattered through "IP addresses". A word and its plural are the same
// word, so "backup" is all of "Backups". The label counts most, then what
// shows beside it, then the other words it's found by; a label that is
// what was typed, or starts with it, comes first.

/** Something the command bar offers, as it's found. */
export interface Matchable {
  /** What it's called, as the bar shows it. */
  readonly label: string;
  /** What the bar shows beside the label, such as the module it's in. */
  readonly detail?: string;
  /** More words it's found by. */
  readonly keywords?: readonly string[];
}

/** An entry the command bar ranks among the others. */
export interface Rankable extends Matchable {
  /**
   * The score it takes whatever was typed, without matching it: asking
   * the assistant, whose label repeats what was typed.
   */
  readonly rank?: number;
  /**
   * Shown whatever was typed, ranked at least this high: what the search
   * found, which the panel matched on more than the bar sees.
   */
  readonly floor?: number;
}

/** One of the command bar's entries. */
export interface CommandEntry extends Rankable {
  /** Unique in the bar. */
  readonly key: string;
  readonly icon?: ReactNode;
  /** The keys that run it from anywhere, such as "mod+j". */
  readonly shortcut?: string;
  /** Whether a long label, such as a resource's name, is cut to one line rather than wrapped. */
  readonly truncate?: boolean;
  readonly onSelect: () => void;
}

/** A group of the command bar's entries, under its heading. */
export interface CommandSection {
  /** Unique in the bar. */
  readonly key: string;
  readonly heading: string;
  readonly entries: readonly CommandEntry[];
  /** What comes after the entries whatever was typed, such as the link to every search result. */
  readonly last?: CommandEntry;
}

/** How a word typed meets one of a command's words, best first. */
const exact = 3;
const start = 2;
const inside = 1;

/** How much each part of a command counts. */
const labelWeight = 1;
const detailWeight = 0.7;
const keywordWeight = 0.6;

/**
 * Where asking the assistant ranks: after a command whose label has the
 * words typed, or words they begin, or which what shows beside it or its
 * other words name in full, and before weaker matches, so a question goes
 * to the assistant and a command's name, or a word it's known by, to the
 * command.
 */
export const askRank = 1.5;

/**
 * Where what the search found ranks when the bar can't tell why the panel
 * found it, such as by an address it doesn't show: after every command
 * that matches.
 */
export const foundFloor = 0.5;

/** Text as the bar compares it: lowercase, without accents, and with "you're" as one word. */
function fold(text: string): string {
  return text.normalize("NFD").replace(/\p{M}/gu, "").replace(/['’]/g, "").toLowerCase();
}

/** The words of a text: its runs of letters and digits. */
export function wordsOf(text: string): string[] {
  return fold(text)
    .split(/[^\p{L}\p{N}]+/u)
    .filter((word) => word !== "");
}

/** The words a text is found by: its own, and those joined by hyphens as one, so "signin" finds "Sign-in". */
function findable(text: string): string[] {
  const words = wordsOf(text);
  const joined = fold(text)
    .split(/\s+/)
    .map((part) => part.replace(/[^\p{L}\p{N}]/gu, ""))
    .filter((part) => part !== "" && !words.includes(part));
  return [...words, ...joined];
}

/**
 * Whether a word is written in a script that separates words with spaces.
 * In those that don't, such as Chinese or Japanese, a label is one long
 * word, and a single character typed may sit anywhere inside it.
 */
const spaced =
  /[\p{Script=Latin}\p{Script=Cyrillic}\p{Script=Greek}\p{Script=Arabic}\p{Script=Hebrew}]/u;

/** Whether a word is another's plural: "sites" of "site", "boxes" of "box", "policies" of "policy". */
function pluralOf(word: string, of: string): boolean {
  return (
    of.length >= 3 &&
    (word === `${of}s` ||
      word === `${of}es` ||
      (of.endsWith("y") && word === `${of.slice(0, -1)}ies`))
  );
}

/** Whether two words are the same word, one perhaps the other's plural. */
function same(a: string, b: string): boolean {
  return a === b || pluralOf(a, b) || pluralOf(b, a);
}

/** How well a word typed meets one of a command's words, or 0 when it doesn't. */
function meet(typed: string, word: string): number {
  if (same(typed, word)) {
    return exact;
  }
  if (word.startsWith(typed)) {
    return start;
  }
  if ((typed.length >= 3 || !spaced.test(typed)) && word.includes(typed)) {
    return inside;
  }
  return 0;
}

/** How well a word typed meets the best of some words. */
function best(typed: string, words: readonly string[]): number {
  let score = 0;
  for (const word of words) {
    score = Math.max(score, meet(typed, word));
    if (score === exact) {
      break;
    }
  }
  return score;
}

/**
 * Whether the words typed are the label's, in order, from the word at the
 * given place on: the last perhaps only the start of one, as it's typed.
 */
function phraseAt(typed: readonly string[], label: readonly string[], at: number): boolean {
  if (at + typed.length > label.length) {
    return false;
  }
  return typed.every((word, i) => {
    const of = label[at + i] ?? "";
    return same(word, of) || (i === typed.length - 1 && of.startsWith(word));
  });
}

/**
 * How well what was typed matches an entry, higher for better, or null
 * when one of the words typed matches none of the entry's.
 */
export function matchScore(query: string, item: Matchable): number | null {
  const typed = wordsOf(query);
  if (typed.length === 0) {
    return null;
  }
  const label = wordsOf(item.label);
  const labelWords = findable(item.label);
  const detail = item.detail ? findable(item.detail) : [];
  const keywords = (item.keywords ?? []).flatMap(findable);
  // The words of the label that a word typed is or starts.
  const covered = new Set<number>();
  let total = 0;
  for (const word of typed) {
    const score = Math.max(
      best(word, labelWords) * labelWeight,
      best(word, detail) * detailWeight,
      best(word, keywords) * keywordWeight,
    );
    if (score === 0) {
      return null;
    }
    total += score;
    label.forEach((w, i) => {
      if (meet(word, w) >= start) {
        covered.add(i);
      }
    });
  }
  let score = total / typed.length;
  if (typed.length === label.length && typed.every((word, i) => same(word, label[i] ?? ""))) {
    score += 3;
  } else if (phraseAt(typed, label, 0)) {
    score += 1.5;
  } else if (label.some((_, i) => i > 0 && phraseAt(typed, label, i))) {
    score += 1;
  }
  if (label.length > 0) {
    // Of two labels with the words typed, the one with fewer others comes first.
    score += (covered.size / label.length) * 0.5;
  }
  return score;
}

/** An entry's score for what was typed, or null when it isn't shown. */
function entryScore(query: string, entry: Rankable): number | null {
  if (entry.rank !== undefined) {
    return entry.rank;
  }
  const score = matchScore(query, entry);
  if (entry.floor === undefined) {
    return score;
  }
  return Math.max(score ?? 0, entry.floor);
}

/** Whether a section has anything to show. */
function shows(section: { readonly entries: readonly unknown[]; readonly last?: unknown }) {
  return section.entries.length > 0 || section.last !== undefined;
}

/**
 * The sections for what was typed: in each, the entries that match it,
 * best first, and the sections in the order of their best entries, the
 * order they come in where they tie. Sections left with nothing to show
 * are left out. With nothing typed, every section shows as it comes.
 */
export function rankSections<
  E extends Rankable,
  S extends { readonly entries: readonly E[]; readonly last?: unknown },
>(query: string, sections: readonly S[]): S[] {
  if (query.trim() === "") {
    return sections.filter(shows);
  }
  return sections
    .map((section, order) => {
      const entries = section.entries
        .map((entry, i) => ({ entry, i, score: entryScore(query, entry) }))
        .filter((e): e is { entry: E; i: number; score: number } => e.score !== null)
        .sort((a, b) => b.score - a.score || a.i - b.i);
      return {
        section: { ...section, entries: entries.map((e) => e.entry) },
        order,
        top: entries[0]?.score ?? 0,
      };
    })
    .filter((s) => shows(s.section))
    .sort((a, b) => b.top - a.top || a.order - b.order)
    .map((s) => s.section);
}
