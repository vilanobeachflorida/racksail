import { Pencil, Trash2 } from "lucide-react";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { type Phase, phaseOf, type Resource } from "@/app/screens/resources/kinds";
import { PhaseBadge } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Badge } from "@/design/components/ui/display";
import { cn } from "@/lib/utils";
import { m } from "./text";

/** A titled part of a network screen; its tables take their name from its title. */
export function Section({
  id,
  title,
  description,
  actions,
  children,
}: {
  /** The title's id, which the section's tables are labelled by. */
  id: string;
  title: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
}) {
  return (
    <Card aria-labelledby={id}>
      <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-3">
        <div className="flex min-w-0 flex-col gap-1">
          <CardTitle id={id}>{title}</CardTitle>
          {description ? <CardDescription>{description}</CardDescription> : null}
        </div>
        {actions ? <div className="flex flex-wrap gap-2">{actions}</div> : null}
      </CardHeader>
      <CardContent>{children}</CardContent>
    </Card>
  );
}

/** A value people copy as it is: an address, a name, a port. */
export function Mono({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <code className={cn("break-all font-mono text-xs", className)} translate="no">
      {children}
    </code>
  );
}

/** A list of values such as addresses or networks, or a word saying there are none. */
export function Values({ values, none }: { values?: readonly string[] | null; none?: ReactNode }) {
  const intl = useIntl();
  if (!values?.length) {
    return (
      <span className="text-muted-foreground">
        {none ?? intl.formatMessage(m("network.value.none"))}
      </span>
    );
  }
  return (
    <ul className="flex flex-wrap gap-1">
      {values.map((v) => (
        <li key={v}>
          <Badge variant="outline">
            <Mono>{v}</Mono>
          </Badge>
        </li>
      ))}
    </ul>
  );
}

/** What an address is for: shared, dedicated, a name server's, mail's or reserved. */
export function RoleBadge({ role }: { role: string }) {
  const intl = useIntl();
  const known = ["shared", "dedicated", "nameserver", "mail", "reserved"].includes(role);
  return (
    <Badge variant={role === "dedicated" ? "accent" : "neutral"}>
      {known ? intl.formatMessage(m("network.role"), { role }) : role}
    </Badge>
  );
}

/** A resource's phase, as the generic screens show it. */
export function ResourcePhase({ resource }: { resource: Resource }) {
  return <PhaseBadge phase={phaseOf(resource) as Phase} />;
}

/** A row's edit and delete buttons, named after what they act on. */
export function RowActions({
  name,
  canEdit,
  canDelete,
  onEdit,
  onDelete,
}: {
  name: string;
  canEdit: boolean;
  canDelete: boolean;
  onEdit: () => void;
  onDelete: () => void;
}) {
  const intl = useIntl();
  return (
    <div className="flex justify-end gap-1">
      {canEdit ? (
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label={intl.formatMessage(m("network.edit_named"), { name })}
          onClick={onEdit}
        >
          <Pencil aria-hidden="true" />
        </Button>
      ) : null}
      {canDelete ? (
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label={intl.formatMessage(m("network.delete_named"), { name })}
          onClick={onDelete}
        >
          <Trash2 aria-hidden="true" />
        </Button>
      ) : null}
    </div>
  );
}

/** Yes or no, in words. */
export function YesNo({ value }: { value: boolean | undefined }) {
  const intl = useIntl();
  return <>{intl.formatMessage(m("network.value.yes_no"), { value: value ? "yes" : "no" })}</>;
}
