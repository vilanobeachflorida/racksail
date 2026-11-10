import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { IntlProvider, useIntl } from "react-intl";
import { isOn, useModuleStates } from "@/app/modules";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import { ModuleOff } from "@/app/screens/resources/layout";
import { defaultLocale, useShownLocale } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import { isPseudoLocale } from "@/lib/pseudo-locales";

export { m } from "./ids";

const catalogs = import.meta.glob<Messages>("./messages/screens/*.json", { import: "default" });

function load(locale: string): Promise<Messages> {
  const loader = catalogs[`./messages/screens/${locale}.json`];
  return loader ? loader() : Promise.resolve({});
}

/** The screens' messages in a locale: English, with any translation on top. */
export async function loadDnsMessages(locale: string): Promise<Messages> {
  if (isPseudoLocale(locale)) {
    const [{ pseudoMessages }, english] = await Promise.all([
      import("@/lib/pseudo"),
      load(defaultLocale),
    ]);
    return pseudoMessages(english, locale);
  }
  const layers = locale === defaultLocale ? [defaultLocale] : [defaultLocale, locale];
  return Object.assign({}, ...(await Promise.all(layers.map(load))));
}

/** Shows its children with the module's screen messages beside those already loaded. */
export function DnsMessages({
  children,
  fallback = <ScreenSkeleton />,
}: {
  children: ReactNode;
  fallback?: ReactNode;
}) {
  const intl = useIntl();
  const locale = useShownLocale();
  const loaded = useQuery({
    queryKey: ["dns-messages", locale],
    queryFn: () => loadDnsMessages(locale),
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

/** Shows the module's screen while it is on, and what it would do while it is off. */
function WhileOn({ children }: { children: ReactNode }) {
  const states = useModuleStates();
  if (!isOn(states, "dns")) {
    return <ModuleOff module="dns" />;
  }
  return children;
}

/** A screen of the module, with the panel's screen messages and its own. */
export function DnsScreen({ children }: { children: ReactNode }) {
  return (
    <ScreenMessages>
      <DnsMessages>
        <WhileOn>{children}</WhileOn>
      </DnsMessages>
    </ScreenMessages>
  );
}

/** Something the module adds to another screen, which has the panel's messages already. */
export function DnsPart({ children, fallback }: { children: ReactNode; fallback?: ReactNode }) {
  return <DnsMessages {...(fallback === undefined ? {} : { fallback })}>{children}</DnsMessages>;
}
