import { Link } from "@tanstack/react-router";
import {
  ArrowRightLeft,
  AtSign,
  Blocks,
  Globe,
  ListChecks,
  Monitor,
  Network,
  Store,
  Users,
} from "lucide-react";
import type { ReactNode } from "react";
import { type MessageDescriptor, useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import type { ModuleId } from "@/modules/registry";
import { useOpenAccountPath } from "../identity/open-account";
import { isOn, useModuleStates } from "../modules";
import { onboardingMessages as m } from "./messages";
import type { StepProps } from "./step";

function Choice({
  to,
  icon,
  title,
  description,
}: {
  to: string;
  icon: ReactNode;
  title: string;
  description: string;
}) {
  return (
    <Link
      to={to}
      className="flex gap-3 rounded-lg border p-4 hover:bg-accent focus-visible:focus-ring [&_svg]:size-5 [&_svg]:shrink-0 [&_svg]:text-primary"
    >
      {icon}
      <span className="flex flex-col gap-1">
        <span className="font-medium">{title}</span>
        <span className="text-muted-foreground text-sm">{description}</span>
      </span>
    </Link>
  );
}

/**
 * Where to go from here: a first step for each module the profile turned
 * on that adds something, opening an account first where what's added
 * belongs to one, and a migration where it would bring something: sites,
 * mail or zones from another panel, or a home server's shares, apps and
 * VMs. It says how to turn migration on while it's off. While hosting is
 * on, a plan comes before the account, which opens on one with its
 * hosting, where every other screen opens one. With none of those on, the
 * step offers the modules. Finishing the wizard stops the panel offering
 * it.
 */
export default function StartStep({ onFinish }: StepProps) {
  const intl = useIntl();
  const states = useModuleStates();
  const on = (id: ModuleId) => isOn(states, id);
  const openAccount = useOpenAccountPath();
  const choices: { id: string; to: string; icon: ReactNode; title: string; help: string }[] = [];
  const add = (
    id: string,
    to: string,
    icon: ReactNode,
    title: MessageDescriptor,
    help: MessageDescriptor,
  ) =>
    choices.push({
      id,
      to,
      icon,
      title: intl.formatMessage(title),
      help: intl.formatMessage(help),
    });
  if (on("hosting")) {
    add(
      "hosting",
      "/hosting/plans/new",
      <ListChecks aria-hidden="true" />,
      m.startPlan,
      m.startPlanHelp,
    );
  }
  if ((["web", "mail", "databases", "marketplace"] as const).some(on)) {
    add(
      "account",
      openAccount,
      <Users aria-hidden="true" />,
      m.startAccount,
      on("hosting") ? m.startAccountOnPlanHelp : m.startAccountHelp,
    );
  }
  if (on("web")) {
    add("web", "/web/sites/new", <Globe aria-hidden="true" />, m.startSite, m.startSiteHelp);
  }
  if (on("mail")) {
    add("mail", "/mail/domains/new", <AtSign aria-hidden="true" />, m.startMail, m.startMailHelp);
  }
  if (on("dns")) {
    add("dns", "/dns/zones/new", <Network aria-hidden="true" />, m.startZone, m.startZoneHelp);
  }
  if (on("vms")) {
    add(
      "vms",
      "/vms/machines/new",
      <Monitor aria-hidden="true" />,
      m.startMachine,
      m.startMachineHelp,
    );
  }
  if (on("marketplace")) {
    add("marketplace", "/marketplace", <Store aria-hidden="true" />, m.startApp, m.startAppHelp);
  }
  const fromPanels = (["web", "mail", "dns"] as const).some(on);
  if (fromPanels || (["shares", "containers", "vms"] as const).some(on)) {
    const [help, offHelp] = fromPanels
      ? [m.startMigrationHelp, m.startMigrationOffHelp]
      : [m.startHomeMigrationHelp, m.startHomeMigrationOffHelp];
    add(
      "migration",
      on("migration") ? "/migration/new" : "/migration",
      <ArrowRightLeft aria-hidden="true" />,
      m.startMigration,
      on("migration") ? help : offHelp,
    );
  }
  if (choices.length === 0) {
    add(
      "modules",
      "/settings/modules",
      <Blocks aria-hidden="true" />,
      m.startModules,
      m.startModulesHelp,
    );
  }
  return (
    <div className="flex flex-col gap-4">
      <div className="grid gap-3 md:grid-cols-3">
        {choices.map((c) => (
          <Choice key={c.id} to={c.to} icon={c.icon} title={c.title} description={c.help} />
        ))}
      </div>
      <div>
        <Button onClick={onFinish}>{intl.formatMessage(m.finish)}</Button>
      </div>
    </div>
  );
}
