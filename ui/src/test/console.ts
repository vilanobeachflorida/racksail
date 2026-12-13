import { format } from "node:util";
import { afterEach, beforeEach } from "vitest";

/*
 * A screen that crashes into its error boundary, a list whose keys repeat
 * or a query that answers nothing only says so on the console, so a test
 * that looks at what was sent still passes, and reporters leave out what
 * passing tests print. A test fails instead on what it says as an error or
 * a warning, unless it allowed it, as a test that means a part to fail does.
 * What is said between tests, which no test answers for, is printed.
 */

const said: string[] = [];
let allowed: RegExp[] = [];
let running = false;

/** Lets the running test say what matches on the console, such as the error of a part it means to fail. */
export function allowConsole(...patterns: RegExp[]) {
  allowed.push(...patterns);
}

/** Takes what the running test said on the console and didn't allow, so it no longer fails the test. */
export function takeConsole(): string[] {
  return said.splice(0);
}

/** Makes every test fail that says something on the console as an error or a warning it didn't allow. */
export function failOnConsole() {
  for (const level of ["error", "warn"] as const) {
    // biome-ignore lint/suspicious/noConsole: the guard stands in for the console's own methods
    const original = console[level];
    console[level] = (...args: unknown[]) => {
      const text = format(...args);
      if (allowed.some((pattern) => pattern.test(text))) {
        return;
      }
      if (running) {
        said.push(`console.${level}: ${text}`);
      } else {
        original.apply(console, args);
      }
    };
  }
  beforeEach(() => {
    said.length = 0;
    allowed = [];
    running = true;
  });
  afterEach(() => {
    running = false;
    allowed = [];
    const out = takeConsole();
    if (out.length > 0) {
      throw new Error(`The test said on the console what it didn't allow:\n\n${out.join("\n\n")}`);
    }
  });
}
