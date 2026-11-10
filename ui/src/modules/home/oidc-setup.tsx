import { useIntl } from "react-intl";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import type { ResourceContext } from "@/modules/types";
import { type ClientSpec, type ClientStatus, partsOf, useOIDCProvider } from "./api";
import { HomeMessages } from "./catalog";
import { CopyButton, m } from "./parts";

/** One value an app is set up with, to copy into its settings. */
function Value({ label, value }: { label: string; value: string }) {
  const intl = useIntl();
  return (
    <>
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="flex min-w-0 items-center gap-1">
        <span className="truncate font-mono text-xs">{value}</span>
        <CopyButton text={value} label={intl.formatMessage(m("home.once.copy"))} />
      </dd>
    </>
  );
}

/**
 * What an app is set up with to sign in with Racksail: the issuer, which
 * most apps find the rest from, its client ID, and the endpoints for those
 * that ask for each.
 */
function Setup({ resource }: ResourceContext) {
  const intl = useIntl();
  const provider = useOIDCProvider();
  const { spec, status } = partsOf<ClientSpec, ClientStatus>(resource);
  if (provider.isPending) {
    return <Skeleton className="h-40 w-full" />;
  }
  if (provider.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("home.oidc.failed"))}
        error={provider.error}
        onRetry={() => void provider.refetch()}
      />
    );
  }
  const info = provider.data;
  return (
    <div className="flex flex-col gap-4">
      <p className="text-sm">{intl.formatMessage(m("home.oidc.lead"))}</p>
      {info.issuer.startsWith("https://localhost") ? (
        <Alert tone="warning">{intl.formatMessage(m("home.oidc.noHostname"))}</Alert>
      ) : null}
      <dl className="grid gap-x-6 gap-y-2 text-sm sm:grid-cols-[max-content_minmax(0,1fr)]">
        <Value
          label={intl.formatMessage(m("home.oidc.issuer"))}
          value={status.issuer ?? info.issuer}
        />
        <Value label={intl.formatMessage(m("home.oidc.clientId"))} value={spec.clientId ?? ""} />
        <dt className="text-muted-foreground">{intl.formatMessage(m("home.oidc.secret"))}</dt>
        <dd>
          {intl.formatMessage(
            spec.public ? m("home.oidc.secretPublic") : m("home.oidc.secretKept"),
          )}
        </dd>
        <Value
          label={intl.formatMessage(m("home.oidc.scopes"))}
          value={(info.scopes ?? []).join(" ")}
        />
        <Value label={intl.formatMessage(m("home.oidc.discovery"))} value={info.discovery} />
        <Value
          label={intl.formatMessage(m("home.oidc.authorization"))}
          value={info.authorization}
        />
        <Value label={intl.formatMessage(m("home.oidc.token"))} value={info.token} />
        <Value label={intl.formatMessage(m("home.oidc.userinfo"))} value={info.userinfo} />
        <Value label={intl.formatMessage(m("home.oidc.keys"))} value={info.keys} />
      </dl>
      <p className="text-muted-foreground text-sm">{intl.formatMessage(m("home.oidc.groups"))}</p>
    </div>
  );
}

export default function OIDCSetupTab(props: ResourceContext) {
  return (
    <HomeMessages>
      <Setup {...props} />
    </HomeMessages>
  );
}
