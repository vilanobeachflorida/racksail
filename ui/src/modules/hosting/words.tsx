import { useQuery } from "@tanstack/react-query";
import { type ComponentType, type ReactNode, useMemo } from "react";
import { IntlProvider, useIntl } from "react-intl";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import { Skeleton } from "@/design/components/ui/skeleton";
import { defaultLocale, useShownLocale } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import { isPseudoLocale } from "@/lib/pseudo-locales";

// The words of the module's screens load with them, apart from the shell's,
// so the panel's first screen stays small; translations go on top of English.
const catalogs = import.meta.glob<Messages>("./messages/screens/*.json", { import: "default" });

/** The words of the module's screens in a language, English where a translation leaves some out. */
export async function loadHostingWords(locale: string): Promise<Messages> {
  if (isPseudoLocale(locale)) {
    const [{ pseudoMessages }, english] = await Promise.all([
      import("@/lib/pseudo"),
      loadHostingWords(defaultLocale),
    ]);
    return pseudoMessages(english, locale);
  }
  const layers = locale === defaultLocale ? [defaultLocale] : [defaultLocale, locale];
  const loaded = await Promise.all(
    layers.map((layer) => catalogs[`./messages/screens/${layer}.json`]?.() ?? Promise.resolve({})),
  );
  return Object.assign({}, ...loaded);
}

/** Shows its children with the words of the module's screens beside the shell's, once they have loaded. */
export function HostingWords({ children, fallback }: { children: ReactNode; fallback: ReactNode }) {
  const intl = useIntl();
  const locale = useShownLocale();
  const loaded = useQuery({
    queryKey: ["hosting-words", locale],
    queryFn: () => loadHostingWords(locale),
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

/**
 * A part of the module with its screens' words and, for those that show
 * the panel's change dialogs, phases and moments, the panel's screens'
 * words too.
 */
export function withScreenWords<P extends object>(
  Part: ComponentType<P>,
  { panel = true }: { panel?: boolean } = {},
): ComponentType<P> {
  // A card waits as cards do, and a screen as screens do.
  const fallback = panel ? <ScreenSkeleton /> : <Skeleton className="h-40 w-full rounded-lg" />;
  function WithScreenWords(props: P) {
    const part = (
      <HostingWords fallback={fallback}>
        <Part {...props} />
      </HostingWords>
    );
    return panel ? <ScreenMessages fallback={fallback}>{part}</ScreenMessages> : part;
  }
  return WithScreenWords;
}
