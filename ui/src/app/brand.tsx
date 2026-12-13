import { useIntl } from "react-intl";
import { Logo, Mark } from "@/design/components/mark";
import { useTheme } from "@/design/theme/provider";
import { cn } from "@/lib/utils";
import { messages } from "./messages";

/** The name the panel goes by: a server's or reseller's brand, or Racksail. */
export function useBrandName(): string {
  const intl = useIntl();
  return useTheme().brandName ?? intl.formatMessage(messages.name);
}

/**
 * The logo, as the top bar and the sign-in screens show it: a server's or
 * reseller's logo when its theme has one, with its mark on narrow screens;
 * a brand's mark and name when it has a name but no logo; or else
 * Racksail's logo, drawn rather than its mark beside the name typed, with
 * the mark alone on narrow screens. Full shows the whole logo on every
 * width. It's decorative unless named, when its drawing or image carries
 * the name; a name it shows as text carries it anyway.
 */
export function BrandLogo({ full = false, named = false }: { full?: boolean; named?: boolean }) {
  const { assets, mode, brandName } = useTheme();
  const name = useBrandName();
  const label = named ? name : undefined;
  const logo =
    mode === "dark" ? (assets.logoDark ?? assets.logoLight) : (assets.logoLight ?? assets.logoDark);
  if (logo) {
    const narrow = !full && assets.mark;
    return (
      <>
        {narrow ? <img src={assets.mark} alt="" className="h-7 w-auto lg:hidden" /> : null}
        <img
          src={logo}
          alt={label ?? ""}
          className={cn("h-7 w-auto max-w-48 object-contain", narrow && "hidden lg:block")}
        />
      </>
    );
  }
  if (brandName) {
    // A brand without a logo goes by its name, typed beside its mark.
    return (
      <>
        <BrandMark className="h-7" />
        <span className={cn(!full && "hidden lg:inline")}>{name}</span>
      </>
    );
  }
  if (assets.mark) {
    return <BrandMark className="h-7" label={label} />;
  }
  return (
    <>
      {full ? null : <Mark className="h-7 lg:hidden" label={label} />}
      <Logo className={cn("h-8", !full && "hidden lg:block")} label={label} />
    </>
  );
}

/**
 * The mark: a server's or reseller's when its theme has one, or Racksail's.
 * It's decorative unless a label names it.
 */
export function BrandMark({ className, label }: { className?: string; label?: string }) {
  const { assets } = useTheme();
  return assets.mark ? (
    <img src={assets.mark} alt={label ?? ""} className={cn("w-auto", className)} />
  ) : (
    <Mark className={className} label={label} />
  );
}
