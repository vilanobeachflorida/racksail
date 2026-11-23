import { lazy, type ReactNode, Suspense, useEffect } from "react";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import { cn } from "@/lib/utils";
import type { HomeCard, LazyComponent } from "@/modules/types";
import { QuickActions, RecentActivity } from "./activity";
import { useAddonEntries } from "./addons";
import { messages } from "./messages";
import {
  homeCards,
  type ResolvedHomeCard,
  useActiveModules,
  usePermission,
  useRestsReady,
} from "./modules";
import { PanelStatus } from "./status";

/** Who may see the event timeline, as internal/api checks it. */
const eventReadPermission = "core.event.read";

// The inbox's code loads apart from the shell; its words are the shell's.
const InboxCard = lazy(() => import("./screens/inbox/card"));
// Add-ons' cards load only when there are some.
const AddonCards = lazy(() => import("./addon-cards"));
// The setup wizard's card loads with its words, for the server's admins.
const SetupCard = lazy(() => import("./onboarding/card"));

/** Who may see the setup wizard, as internal/installer/setupapi checks it. */
const setupReadPermission = "core.setup.read";

// One lazy component per card loader, so re-rendering the home screen never
// loads or remounts a card.
const lazyCards = new WeakMap<LazyComponent, ReturnType<typeof lazy>>();

function lazyCard(load: LazyComponent) {
  let card = lazyCards.get(load);
  if (!card) {
    card = lazy(load);
    lazyCards.set(load, card);
  }
  return card;
}

/**
 * A module's home card, which shows once its code and the module's rest,
 * with the rest of its words, have loaded; both start loading at once.
 */
function ModuleCard({ card, loading }: { card: ResolvedHomeCard; loading: ReactNode }) {
  const ready = useRestsReady([card.module]);
  useEffect(() => {
    card.card().catch(() => {});
  }, [card.card]);
  if (!ready) {
    return loading;
  }
  const Card = lazyCard(card.card);
  return <Card />;
}

const spans: Record<NonNullable<HomeCard["size"]>, string> = {
  small: "",
  medium: "md:col-span-2",
  large: "md:col-span-2 xl:col-span-3",
};

/**
 * The home screen: what needs the person's attention first, then the
 * panel's status, quick actions, recent activity and the cards modules and
 * add-ons add.
 */
export function Home() {
  const intl = useIntl();
  const modules = useActiveModules();
  const allowed = usePermission();
  const addonCards = useAddonEntries("ui.card");
  const loading = <Skeleton className="h-40 w-full rounded-lg" />;
  return (
    <div className="mx-auto flex max-w-6xl flex-col gap-6">
      <h1 className="font-semibold text-2xl">{intl.formatMessage(messages.homeTitle)}</h1>
      <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
        {allowed(setupReadPermission) ? (
          <Suspense fallback={null}>
            <div className={cn("empty:hidden", spans.large)}>
              <SetupCard />
            </div>
          </Suspense>
        ) : null}
        <div className={spans.large}>
          <Suspense fallback={loading}>
            <InboxCard />
          </Suspense>
        </div>
        <PanelStatus />
        <QuickActions />
        {allowed(eventReadPermission) ? <RecentActivity /> : null}
        {homeCards(modules, intl, allowed).map((card) => (
          <div key={card.key} className={cn(spans[card.size ?? "small"])}>
            <Suspense fallback={loading}>
              <ModuleCard card={card} loading={loading} />
            </Suspense>
          </div>
        ))}
        {addonCards.length > 0 ? (
          <Suspense fallback={loading}>
            <AddonCards entries={addonCards} />
          </Suspense>
        ) : null}
      </div>
    </div>
  );
}
