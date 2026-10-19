import axe from "axe-core";

const wcag = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];

/** How long one run of axe over a screen may take on a slow, busy CI runner. */
const axeRun = 5_000;

/**
 * The time limit for a test that runs axe the given number of times:
 * Vitest's usual five seconds for the rest of the test, and time for each
 * run, which takes a fraction of a second on a laptop but can take seconds
 * on CI's runners.
 */
export function axeTimeout(runs = 1): number {
  return 5_000 + runs * axeRun;
}

/**
 * Runs axe on the document or part of it and lists what fails, one line per
 * element. Whole pages also get axe's best practices, such as landmarks and
 * heading order, which don't apply to a component on its own. jsdom has no
 * layout or styles, so color contrast is left to the theme checks, which
 * test every pairing the tokens make. Frames are checked as elements, such
 * as for their titles; what they load, like an add-on's page, isn't the
 * panel's and jsdom doesn't load it.
 */
export async function axeViolations(
  context: Element | Document = document,
  { page = false }: { page?: boolean } = {},
): Promise<string[]> {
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
