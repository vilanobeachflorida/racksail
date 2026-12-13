import type { SVGProps } from "react";
import { cn } from "@/lib/utils";
import { horizontalLogo, mark, smallMark, stackedLogo, wordmark } from "../brand";

interface ArtProps extends SVGProps<SVGSVGElement> {
  /** Makes the drawing an image with this name. Without it, it's decorative. */
  label?: string;
}

function Art({ label, className, viewBox, children, ...props }: ArtProps & { viewBox: string }) {
  return label ? (
    <svg viewBox={viewBox} role="img" aria-label={label} className={className} {...props}>
      <title>{label}</title>
      {children}
    </svg>
  ) : (
    <svg viewBox={viewBox} aria-hidden="true" focusable="false" className={className} {...props}>
      {children}
    </svg>
  );
}

function MarkArt({ art, ...props }: ArtProps & { art: typeof mark | typeof smallMark }) {
  return (
    <Art viewBox={art.viewBox} {...props}>
      <path className="fill-mark-ink" d={art.ink} />
      <path className="fill-mark-sea" d={art.sea} />
    </Art>
  );
}

/**
 * The Racksail mark. It's drawn with theme colors rather than the brand
 * files' fixed ones, so it reads on dark surfaces too: the ink takes the
 * brand color in light mode and the text color in dark mode. Drawings are
 * each a component of their own, so the shell loads only those it shows.
 */
export function Mark({ className, ...props }: ArtProps) {
  return <MarkArt art={mark} className={cn("h-6 w-auto", className)} {...props} />;
}

/**
 * The mark redrawn on a 16-pixel grid, which is clearer at icon sizes up to
 * 24 pixels; the full drawing suits everything larger.
 */
export function SmallMark({ className, ...props }: ArtProps) {
  return <MarkArt art={smallMark} className={cn("h-6 w-auto", className)} {...props} />;
}

/** The wordmark alone. */
export function Wordmark({ className, ...props }: ArtProps) {
  return (
    <Art viewBox={wordmark.viewBox} className={cn("h-5 w-auto", className)} {...props}>
      <path className="fill-mark-ink" d={wordmark.word} />
    </Art>
  );
}

function LogoArt({
  art,
  ...props
}: ArtProps & { art: typeof horizontalLogo | typeof stackedLogo }) {
  return (
    <Art viewBox={art.viewBox} {...props}>
      <path className="fill-mark-ink" d={art.ink} />
      <path className="fill-mark-sea" d={art.sea} />
      <path className="fill-mark-ink" d={art.word} />
    </Art>
  );
}

/** The logo: the mark with the wordmark beside it. */
export function Logo({ className, ...props }: ArtProps) {
  return <LogoArt art={horizontalLogo} className={cn("h-8 w-auto", className)} {...props} />;
}

/** The logo with the wordmark under the mark, for square and narrow spaces. */
export function StackedLogo({ className, ...props }: ArtProps) {
  return <LogoArt art={stackedLogo} className={cn("h-24 w-auto", className)} {...props} />;
}
