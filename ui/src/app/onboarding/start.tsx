import { Link } from "@tanstack/react-router";
import { ArrowRightLeft, Globe, Store } from "lucide-react";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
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
 * Where to go from here: a first site, an app from the catalog or a
 * migration from another panel, each where its module is on. Finishing
 * the wizard stops the panel offering it.
 */
export default function StartStep({ onFinish }: StepProps) {
  const intl = useIntl();
  const states = useModuleStates();
  return (
    <div className="flex flex-col gap-4">
      <div className="grid gap-3 md:grid-cols-3">
        {isOn(states, "web") ? (
          <Choice
            to="/web/sites/new"
            icon={<Globe aria-hidden="true" />}
            title={intl.formatMessage(m.startSite)}
            description={intl.formatMessage(m.startSiteHelp)}
          />
        ) : null}
        {isOn(states, "marketplace") ? (
          <Choice
            to="/marketplace"
            icon={<Store aria-hidden="true" />}
            title={intl.formatMessage(m.startApp)}
            description={intl.formatMessage(m.startAppHelp)}
          />
        ) : null}
        {isOn(states, "migration") ? (
          <Choice
            to="/migration/new"
            icon={<ArrowRightLeft aria-hidden="true" />}
            title={intl.formatMessage(m.startMigration)}
            description={intl.formatMessage(m.startMigrationHelp)}
          />
        ) : null}
      </div>
      <div>
        <Button onClick={onFinish}>{intl.formatMessage(m.finish)}</Button>
      </div>
    </div>
  );
}
