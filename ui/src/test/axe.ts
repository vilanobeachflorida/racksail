import axe from "axe-core";
import { TestRunner } from "vitest";

const wcag = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];

/** How long one run of axe over a screen may take on a slow, busy CI runner. */
const axeRun = 5_000;

/** The time limit of every test, as vite.config.ts sets it. */
export const testTimeout = 20_000;

/**
 * The time limit for a test that runs axe the given number of times: the
 * usual limit for the rest of the test, and time for each run, which takes
 * a fraction of a second on a laptop but can take seconds on CI's runners.
 */
export function axeTimeout(runs = 1): number {
  return testTimeout + runs * axeRun;
}

/**
 * Runs axe on the document or part of it and lists what fails, one line per
 * element. Whole pages also get axe's best practices, such as landmarks and
 * heading order, which don't apply to a component on its own. jsdom has no
 * layout or styles, so color contrast is left to the theme checks, which
 * test every pairing the tokens make. Frames are checked as elements, such
 * as for their titles; what they load, like an add-on's page, isn't the
 * panel's and jsdom doesn't load it. The test that runs it needs a time
 * limit of at least axeTimeout(), or it fails at once rather than now and
 * then on CI.
 */
export async function axeViolations(
  context: Element | Document = document,
  { page = false }: { page?: boolean } = {},
): Promise<string[]> {
  const test = TestRunner.getCurrentTest();
  if (test && test.timeout < axeTimeout()) {
    throw new Error(
      `"${test.name}" runs axe with ${test.timeout} ms for the whole test; give it { timeout: axeTimeout(runs) }`,
    );
  }
  const results = await axe.run(context, {
    runOnly: { type: "tag", values: page ? [...wcag, "best-practice"] : wcag },
    rules: { "color-contrast": { enabled: false } },
    resultTypes: ["violations"],
    iframes: false,
  });
  return results.violations.flatMap((v) =>
    v.nodes.map((n) => `${v.id}: ${v.help} (${n.target.join(" ")})`),
  );
}
