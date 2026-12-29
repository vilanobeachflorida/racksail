import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { RefreshCw } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import {
  Badge,
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, type Status, StatusDot } from "@/design/components/ui/states";
import { toast } from "@/design/components/ui/toaster";
import { designMessages } from "@/design/messages";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useLiveQuery } from "@/lib/live";
import { messages } from "../messages";
import { usePermission } from "../modules";
import { certificateMessages as m } from "../screens/messages";
import { resourcePath, resourceTitle } from "../screens/resources/kinds";
import { type ResourceNames, useResourceNames } from "../screens/resources/names";
import { When } from "../screens/resources/values";
import { TrustCard } from "../trust/card";

type Certificate = Schemas["EdgeCertificate"];
type Certificates = Schemas["CertificateListBody"];
type CertificatesChange = Schemas["EdgeCertificatesChange"];

const certificatesKey = ["edge", "certificates"];

// A certificate that expires within this long needs a look, as the inbox
// says too.
const soon = 14 * 24 * 60 * 60 * 1000;

const statusDots: Record<Certificate["status"], Status> = {
  valid: "ok",
  obtaining: "pending",
  failed: "error",
  missing: "warning",
  expired: "error",
};

/** The names a certificate is for, as the list shows and sorts them. */
function namesOf(c: Certificate): string[] {
  return c.names?.length ? c.names : [c.subject];
}

/** Whether a certificate needs a look: it isn't there, or expires soon. */
function attention(c: Certificate, now: number): boolean {
  if (c.status !== "valid") {
    return c.status !== "obtaining";
  }
  return c.source !== "local" && !!c.notAfter && Date.parse(c.notAfter) - now < soon;
}

/**
 * A resource a certificate is about, by its name, linked to its screen
 * when its kind has one. Its ID stands in while the panel can't name it,
 * as for a resource the person may not see.
 */
function Named({ id, naming }: { id: string; naming: ResourceNames }) {
  const intl = useIntl();
  const { kind, resource, pending } = naming(id);
  if (pending) {
    return <Skeleton className="inline-block h-3 w-16 align-middle" aria-busy="true" />;
  }
  if (!kind || !resource) {
    return (
      <code className="font-mono" translate="no">
        {id}
      </code>
    );
  }
  const name = resourceTitle(kind, resource, intl);
  if (kind.ui.hidden) {
    return <span translate="no">{name}</span>;
  }
  return (
    <Link
      to={resourcePath(kind, id)}
      className="rounded-sm text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
      translate="no"
    >
      {name}
    </Link>
  );
}

function Row({
  cert,
  canRenew,
  naming,
}: {
  cert: Certificate;
  canRenew: boolean;
  naming: ResourceNames;
}) {
  const intl = useIntl();
  const api = useApi();
  const queryClient = useQueryClient();
  const [renewing, setRenewing] = useState(false);
  const renew = async () => {
    setRenewing(true);
    try {
      await unwrap(
        api.POST("/api/v1/edge/certificates/{subject}/renew", {
          params: { path: { subject: cert.subject } },
        }),
      );
      toast.success(intl.formatMessage(m.renewing, { subject: cert.subject }));
      await queryClient.invalidateQueries({ queryKey: certificatesKey });
    } catch (error) {
      toast.error(errorMessage(intl, error));
    } finally {
      setRenewing(false);
    }
  };
  const names = namesOf(cert);
  return (
    <li className="flex flex-col gap-2 p-3">
      <div className="flex flex-wrap items-center gap-3">
        <span className="min-w-0 flex-1 break-all font-medium text-sm" translate="no">
          {names.join(", ")}
        </span>
        {cert.source ? (
          <Badge variant="neutral">{intl.formatMessage(m.source, { source: cert.source })}</Badge>
        ) : null}
        <StatusDot
          status={statusDots[cert.status]}
          label={intl.formatMessage(m.status, { status: cert.status })}
        />
        {canRenew && cert.renewable ? (
          <Button
            size="sm"
            variant="outline"
            busy={renewing}
            aria-label={intl.formatMessage(m.renewLabel, { names: names.join(", ") })}
            onClick={() => void renew()}
          >
            <RefreshCw aria-hidden="true" />
            {intl.formatMessage(m.renew)}
          </Button>
        ) : null}
      </div>
      <dl className="flex flex-wrap gap-x-6 gap-y-1 text-muted-foreground text-xs">
        {cert.notAfter ? (
          <div className="flex gap-1">
            <dt>{intl.formatMessage(m.expires)}</dt>
            <dd>
              <When time={cert.notAfter} />
            </dd>
          </div>
        ) : null}
        {cert.issuer ? (
          <div className="flex gap-1">
            <dt>{intl.formatMessage(m.issuer)}</dt>
            <dd translate="no">{cert.issuer}</dd>
          </div>
        ) : null}
        {cert.source === "uploaded" ? (
          // Uploaded certificates are kept under the ID of the resource
          // that holds them.
          <div className="flex gap-1">
            <dt>{intl.formatMessage(m.uploadedAs)}</dt>
            <dd>
              <Named id={cert.subject} naming={naming} />
            </dd>
          </div>
        ) : null}
        {cert.panel || cert.owners?.length ? (
          <div className="flex flex-wrap gap-1">
            <dt>{intl.formatMessage(m.usedBy)}</dt>
            {cert.panel ? <dd>{intl.formatMessage(m.panel)}</dd> : null}
            {(cert.owners ?? []).map((id) => (
              <dd key={id}>
                <Named id={id} naming={naming} />
              </dd>
            ))}
          </div>
        ) : null}
      </dl>
      {cert.error ? (
        // The error the edge got, in its own words, is there for whoever
        // asks.
        <div className="flex flex-col gap-1 text-xs">
          <p className="text-danger">{intl.formatMessage(m.failed, { status: cert.status })}</p>
          <Collapsible>
            <CollapsibleTrigger className="text-muted-foreground text-xs">
              {intl.formatMessage(designMessages.details)}
            </CollapsibleTrigger>
            <CollapsibleContent>
              <pre
                className="mt-1 max-h-48 overflow-auto whitespace-pre-wrap break-words rounded-md bg-surface-sunken p-2 font-mono"
                translate="no"
              >
                {cert.error}
              </pre>
            </CollapsibleContent>
          </Collapsible>
        </div>
      ) : null}
    </li>
  );
}

/**
 * The certificates the edge serves: those it obtains for sites, apps and
 * the panel, those obtained at a visit, uploaded ones and those it shares
 * with services, with when each expires and whether the edge has it, kept
 * current by their stream. Those the edge keeps itself can be renewed
 * ahead of their schedule.
 */
export default function CertificateSettings() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const list = useLiveQuery<Certificates, CertificatesChange>({
    queryKey: certificatesKey,
    queryFn: () => unwrap(api.GET("/api/v1/edge/certificates")),
    stream: { url: "/api/v1/edge/certificates/stream", types: ["certificates"] },
    apply: (_current, event) => event.data,
  });
  // What the certificates are about, named with one list of each kind
  // however many there are, rather than a request for each.
  const naming = useResourceNames(
    (list.data?.certificates ?? []).flatMap((c) => [
      ...(c.source === "uploaded" ? [c.subject] : []),
      ...(c.owners ?? []),
    ]),
  );
  const now = Date.now();
  // What needs a look comes first, then by name, as uploaded certificates'
  // subjects are their IDs.
  const certs = [...(list.data?.certificates ?? [])].sort(
    (a, b) =>
      Number(attention(b, now)) - Number(attention(a, now)) ||
      (namesOf(a)[0] ?? "").localeCompare(namesOf(b)[0] ?? ""),
  );
  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-6">
      <div className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(messages.certificatesTitle)}</h1>
        <p className="text-muted-foreground">{intl.formatMessage(m.pageDescription)}</p>
      </div>
      <TrustCard />
      <div className="flex flex-col gap-1">
        <h2 className="font-semibold text-lg">{intl.formatMessage(m.listTitle)}</h2>
        <p className="text-muted-foreground text-sm">{intl.formatMessage(m.description)}</p>
      </div>
      {list.isPending ? (
        <Skeleton className="h-48" aria-busy="true" />
      ) : list.isError ? (
        <ErrorState
          title={intl.formatMessage(m.loadFailed)}
          error={list.error}
          onRetry={() => void list.refetch()}
        />
      ) : certs.length === 0 ? (
        <EmptyState
          title={intl.formatMessage(m.none)}
          description={intl.formatMessage(m.noneHelp)}
        />
      ) : (
        <ul
          className="flex flex-col divide-y divide-border rounded-lg border border-border"
          aria-label={intl.formatMessage(messages.certificatesTitle)}
        >
          {certs.map((c) => (
            <Row
              key={`${c.subject} ${c.bundle ?? ""}`}
              cert={c}
              canRenew={allowed("core.certificate.renew")}
              naming={naming}
            />
          ))}
        </ul>
      )}
    </div>
  );
}
