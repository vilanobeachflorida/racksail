import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { IntlProvider, useIntl } from "react-intl";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import { defaultLocale, useShownLocale } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import { isPseudoLocale } from "@/lib/pseudo-locales";

/*
 * The words of the module's screens are a catalog of their own, which
 * loads the first time one of its screens, cards or tabs shows, the way
 * the panel's own screens have theirs: only what the shell shows itself
 * is in the module's other catalogs, its entry's in messages/en.json,
 * which load before the first screen, and its rest's, its commands, tabs
 * and kinds, in messages/rest/en.json; the screens' words are in
 * screens/messages/en.json.
 */

const catalogs = import.meta.glob<Messages>("./screens/messages/*.json", {
  import: "default",
});

/** The screens' messages in a locale: English, with any translation on top. */
export async function loadFilesMessages(locale: string): Promise<Messages> {
  if (isPseudoLocale(locale)) {
    const [{ pseudoMessages }, english] = await Promise.all([
      import("@/lib/pseudo"),
      loadFilesMessages(defaultLocale),
    ]);
    return pseudoMessages(english, locale);
  }
  const layers = locale === defaultLocale ? [defaultLocale] : [defaultLocale, locale];
  const loaded = await Promise.all(
    layers.map((layer) => catalogs[`./screens/messages/${layer}.json`]?.() ?? Promise.resolve({})),
  );
  return Object.assign({}, ...loaded);
}

/**
 * Shows its children with the panel's screen messages, which its change
 * previews use, and the module's screens' own beside the rest, once they
 * have loaded. Every screen, card and tab of the module is wrapped in it.
 */
export function FilesMessages({
  children,
  fallback = <ScreenSkeleton />,
}: {
  children: ReactNode;
  fallback?: ReactNode;
}) {
  return (
    <ScreenMessages fallback={fallback}>
      <FilesCatalog fallback={fallback}>{children}</FilesCatalog>
    </ScreenMessages>
  );
}

/** The module's screens' words beside the rest. */
function FilesCatalog({ children, fallback }: { children: ReactNode; fallback: ReactNode }) {
  const intl = useIntl();
  const locale = useShownLocale();
  const loaded = useQuery({
    queryKey: ["files", "messages", locale],
    queryFn: () => loadFilesMessages(locale),
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: Number.POSITIVE_INFINITY,
    retry: false,
  });
  const messages = useMemo(
    () => (loaded.data ? { ...(intl.messages as Record<string, string>), ...loaded.data } : null),
    [intl.messages, loaded.data],
  );
  if (loaded.isError) {
    // The route's error screen says what went wrong.
    throw loaded.error;
  }
  if (!messages) {
    return fallback;
  }
  return (
    <IntlProvider
      locale={intl.locale}
      defaultLocale={intl.defaultLocale}
      messages={messages}
      onError={intl.onError}
      {...(intl.timeZone ? { timeZone: intl.timeZone } : {})}
      formats={intl.formats}
      defaultFormats={intl.defaultFormats}
      textComponent={intl.textComponent}
    >
      {children}
    </IntlProvider>
  );
}
