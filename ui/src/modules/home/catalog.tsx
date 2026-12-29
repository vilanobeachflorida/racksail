import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { IntlProvider, useIntl } from "react-intl";
import { ScreenMessages } from "@/app/screens/catalog";
import { Skeleton } from "@/design/components/ui/skeleton";
import { defaultLocale, useShownLocale } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import { isPseudoLocale } from "@/lib/pseudo-locales";

/*
 * The module's catalogs in messages/ and messages/rest/ load with the
 * shell, so they hold only what the shell shows before any of the module's
 * screens: its name, its entries in the sidebar, the command bar and the
 * inbox, its home card's title, the assistant's hint and its kinds' words.
 * What the screens and the home card say is in messages/screens/, one file
 * per language like the others, which loads with the first of them.
 */
const catalogs = import.meta.glob<Messages>("./messages/screens/*.json", { import: "default" });

async function load(locale: string): Promise<Messages> {
  if (isPseudoLocale(locale)) {
    const [{ pseudoMessages }, english] = await Promise.all([
      import("@/lib/pseudo"),
      load(defaultLocale),
    ]);
    return pseudoMessages(english, locale);
  }
  const layers = locale === defaultLocale ? [defaultLocale] : [defaultLocale, locale];
  const loaded = await Promise.all(
    layers.map((layer) => catalogs[`./messages/screens/${layer}.json`]?.() ?? Promise.resolve({})),
  );
  return Object.assign({}, ...loaded);
}

/**
 * Shows its children with the module's screens' messages beside the
 * others, once they've loaded. The home card needs no more; the module's
 * screens are wrapped in HomeMessages.
 */
export function HomeCatalog({ children, fallback }: { children: ReactNode; fallback: ReactNode }) {
  const intl = useIntl();
  const locale = useShownLocale();
  const loaded = useQuery({
    queryKey: ["home", "messages", locale],
    queryFn: () => load(locale),
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: Number.POSITIVE_INFINITY,
    retry: false,
  });
  const messages = useMemo(
    () => (loaded.data ? { ...(intl.messages as Record<string, string>), ...loaded.data } : null),
    [intl.messages, loaded.data],
  );
  if (loaded.isError) {
    // The screen's error boundary says what went wrong.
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

/**
 * Shows its children with the words they need once they've loaded: the
 * panel's screens' messages, which the change previews and resource states
 * the module's screens share with the panel's use, since the module's own
 * routes and settings pages aren't among the panel's screens, and the
 * module's screens' own. Every screen, settings page and tab of the module
 * is wrapped in it.
 */
export function HomeMessages({
  children,
  fallback = <Skeleton className="h-32 w-full" />,
}: {
  children: ReactNode;
  fallback?: ReactNode;
}) {
  return (
    <ScreenMessages fallback={fallback}>
      <HomeCatalog fallback={fallback}>{children}</HomeCatalog>
    </ScreenMessages>
  );
}
