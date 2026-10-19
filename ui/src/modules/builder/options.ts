import { useQuery } from "@tanstack/react-query";
import { defaultLocale, useShownLocale } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import { isPseudoLocale } from "@/lib/pseudo-locales";

// The words for every extension and build option are many, and only the
// build form shows them, so they have a catalog of their own that loads
// with it rather than with the shell.
const catalogs = import.meta.glob<Messages>("./options/messages/*.json", { import: "default" });

function load(locale: string): Promise<Messages> {
  const loader = catalogs[`./options/messages/${locale}.json`];
  return loader ? loader() : Promise.resolve({});
}

/**
 * Loads the words for extensions and build options, English with any
 * translation on top, as the panel loads its own catalogs.
 */
export async function loadOptionMessages(locale: string): Promise<Messages> {
  if (isPseudoLocale(locale)) {
    const [{ pseudoMessages }, english] = await Promise.all([
      import("@/lib/pseudo"),
      loadOptionMessages(defaultLocale),
    ]);
    return pseudoMessages(english, locale);
  }
  const layers = locale === defaultLocale ? [defaultLocale] : [defaultLocale, locale];
  return Object.assign({}, ...(await Promise.all(layers.map(load))));
}

/** The words for extensions and build options, once they have loaded. */
export function useOptionMessages(): Messages | undefined {
  const locale = useShownLocale();
  return useQuery({
    queryKey: ["builder-option-messages", locale],
    queryFn: () => loadOptionMessages(locale),
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: Number.POSITIVE_INFINITY,
    retry: false,
  }).data;
}
