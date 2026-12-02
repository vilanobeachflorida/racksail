/** A chart's value axis: where it runs, and the values it marks. */
export interface ValueAxis {
  min: number;
  max: number;
  /** The values it marks, from min to max. */
  marks: number[];
}

// Marks are these multiples of a power of ten apart, as uPlot's are.
const multiples = [1, 2, 2.5, 5];

// Twenty powers of ten of steps from the smallest that could fit, which is
// more than any formatter rounds away.
const steps = 20 * multiples.length;

/** A multiple of a power of ten, read from its digits so that it's exact: 3 × 0.1 is 0.3. */
function times(multiple: number, exponent: number): number {
  return Number(`${multiple}e${exponent}`);
}

/**
 * The value axis for values from low to high, with at most `most` marks.
 * It runs from zero, or from below it when values go there, to a round
 * number at or above the highest, so that a nearly flat line looks flat
 * and the area under one is as big as its values. Its marks are 1, 2, 2.5
 * or 5 times a power of ten apart, the closest that fit, unless two of
 * them would read the same once formatted, as values 0.01 apart do as
 * percentages with one decimal; then they're further apart.
 */
export function valueAxis(
  low: number,
  high: number,
  format: (value: number) => string,
  most: number,
): ValueAxis {
  const from = Math.min(0, low);
  const to = Math.max(0, high) > from ? Math.max(0, high) : from + 1;
  // Three marks at least, for values on both sides of zero.
  const limit = Math.max(3, Math.floor(most));
  const smallest = Math.floor(Math.log10((to - from) / (limit - 1)));
  let fitting: ValueAxis | undefined;
  for (let i = 0; i < steps; i++) {
    const multiple = multiples[i % multiples.length] ?? 1;
    const exponent = smallest + Math.floor(i / multiples.length);
    const step = times(multiple, exponent);
    // A little slack, so that an end that is a multiple of the step, but
    // doesn't divide by it exactly in floating point, adds no mark. The
    // axis has two marks however long the step, since it isn't empty.
    const start = Math.floor(from / step + 1e-9);
    const end = Math.max(start + 1, Math.ceil(to / step - 1e-9));
    if (end - start + 1 > limit) {
      continue;
    }
    const marks: number[] = [];
    for (let k = start; k <= end; k++) {
      marks.push(times(k * multiple, exponent));
    }
    const axis = {
      min: times(start * multiple, exponent),
      max: times(end * multiple, exponent),
      marks,
    };
    if (new Set(marks.map(format)).size === marks.length) {
      return axis;
    }
    fitting ??= axis;
  }
  // A formatter that reads every value the same gets the closest marks.
  return fitting ?? { min: from, max: to, marks: [from, to] };
}
