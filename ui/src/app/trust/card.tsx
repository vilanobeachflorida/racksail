import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useId, useState } from "react";
import { FormattedList, useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Card, CardDescription, CardHeader, CardTitle } from "@/design/components/ui/card";
import { ConfirmDialog } from "@/design/components/ui/confirm-dialog";
import {
  Alert,
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { toast } from "@/design/components/ui/toaster";
import { ApiError, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { usePermission } from "../modules";
import { ScreenMessages } from "../screens/catalog";
import { When } from "../screens/resources/values";
import { DownloadCertificate, TrustGuide } from "./guide";
import { m } from "./messages";

type Authority = Schemas["CertificateAuthority"];

const authorityKey = ["edge", "authority"];

/** Makes the server's certificate anew, once someone has read what that means. */
function Replace({ urgent }: { urgent: boolean }) {
  const intl = useIntl();
  const api = useApi();
  const queryClient = useQueryClient();
  const [busy, setBusy] = useState(false);
  const replace = async () => {
    setBusy(true);
    try {
      const made = await unwrap(api.POST("/api/v1/edge/authority/replace"));
      queryClient.setQueryData<Authority>(authorityKey, made);
      toast.success(intl.formatMessage(m("trust.replaced")));
    } catch (error) {
      toast.error(errorMessage(intl, error));
      throw error;
    } finally {
      setBusy(false);
    }
  };
  return (
    <ConfirmDialog
      trigger={
        <Button variant={urgent ? "outline" : "ghost"} aria-haspopup="dialog">
          {intl.formatMessage(m("trust.replace"))}
        </Button>
      }
      title={intl.formatMessage(m("trust.replaceTitle"))}
      description={intl.formatMessage(m("trust.replaceHelp"))}
      confirmLabel={intl.formatMessage(m("trust.replace"))}
      busy={busy}
      onConfirm={replace}
    />
  );
}

function Fact({ term, children }: { term: string; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-0.5">
      <dt className="text-muted-foreground text-xs">{term}</dt>
      <dd className="break-words">{children}</dd>
    </div>
  );
}

function Trust({ authority }: { authority: Authority }) {
  const intl = useIntl();
  const id = useId();
  const allowed = usePermission();
  // Whoever downloads the file needs the steps next.
  const [guide, setGuide] = useState(false);
  const uncovered = authority.uncovered ?? [];
  const mayReplace = allowed("core.certificate.replace");
  return (
    <Card aria-labelledby={id}>
      <CardHeader>
        <CardTitle id={id}>{intl.formatMessage(m("trust.title"))}</CardTitle>
        <CardDescription>
          {intl.formatMessage(m(authority.panel ? "trust.help" : "trust.notPanel"))}
        </CardDescription>
      </CardHeader>
      {uncovered.length > 0 ? (
        <Alert
          tone="warning"
          title={intl.formatMessage(m("trust.uncoveredTitle"), {
            names: intl.formatList(uncovered),
          })}
        >
          {intl.formatMessage(m("trust.uncovered"), { count: uncovered.length })}
        </Alert>
      ) : null}
      <div className="flex flex-wrap items-center gap-2">
        <DownloadCertificate onClick={() => setGuide(true)} />
        {mayReplace ? <Replace urgent={uncovered.length > 0} /> : null}
      </div>
      <Collapsible open={guide} onOpenChange={setGuide}>
        <CollapsibleTrigger>{intl.formatMessage(m("trust.how"))}</CollapsibleTrigger>
        <CollapsibleContent className="pt-3">
          <TrustGuide name={authority.name} />
        </CollapsibleContent>
      </Collapsible>
      <Collapsible>
        <CollapsibleTrigger>{intl.formatMessage(m("trust.details"))}</CollapsibleTrigger>
        <CollapsibleContent className="pt-3">
          <dl className="flex flex-col gap-3 text-sm">
            <Fact term={intl.formatMessage(m("trust.name"))}>
              <span translate="no">{authority.name}</span>
            </Fact>
            <Fact term={intl.formatMessage(m("trust.covers"))}>
              <span translate="no">
                <FormattedList type="unit" value={authority.names ?? []} />
              </span>
            </Fact>
            <Fact term={intl.formatMessage(m("trust.expires"))}>
              <When time={authority.notAfter} />
            </Fact>
            {authority.firstDownload ? (
              <Fact term={intl.formatMessage(m("trust.firstDownload"))}>
                <When time={authority.firstDownload} />
              </Fact>
            ) : null}
            <Fact term={intl.formatMessage(m("trust.fingerprint"))}>
              <code className="break-all font-mono text-xs" translate="no">
                {authority.fingerprint}
              </code>
            </Fact>
          </dl>
        </CollapsibleContent>
      </Collapsible>
      <p className="text-muted-foreground text-xs">{intl.formatMessage(m("trust.limits"))}</p>
    </Card>
  );
}

function Loaded() {
  const intl = useIntl();
  const api = useApi();
  const authority = useQuery({
    queryKey: authorityKey,
    queryFn: () => unwrap(api.GET("/api/v1/edge/authority")),
  });
  if (authority.isPending) {
    return <Skeleton className="h-52" aria-busy="true" />;
  }
  if (authority.isError) {
    // A server that couldn't make one has nothing to offer here.
    return authority.error instanceof ApiError &&
      authority.error.code === "edge.no_authority" ? null : (
      <ErrorState
        title={intl.formatMessage(m("trust.loadFailed"))}
        error={authority.error}
        onRetry={() => void authority.refetch()}
      />
    );
  }
  return <Trust authority={authority.data} />;
}

/** The certificate that has devices trust the server, and how to give it to them. */
export function TrustCard() {
  return (
    <ScreenMessages catalog="trust" fallback={<Skeleton className="h-52" aria-busy="true" />}>
      <Loaded />
    </ScreenMessages>
  );
}
