import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { Database } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { NoAccountYet } from "@/app/identity/no-account";
import { createResource, listResources } from "@/app/screens/resources/api";
import { newResourceID } from "@/app/screens/resources/ids";
import { useKinds } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { Field } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { paths, useDatabaseKinds, useEngines } from "./api";
import { DatabasesMessages } from "./catalog";
import { engineName, m, useChange } from "./parts";

export type Placement = Schemas["DatabasesPlacement"];

const namePattern = /^[a-z][a-z0-9_]{0,47}$/;

/** The accounts the person may see, which new databases can belong to. */
function useAccounts() {
  const api = useApi();
  const kinds = useKinds();
  const account = kinds.data?.find((k) => k.name === "core.account");
  return useQuery({
    queryKey: ["resources", "core.account", "owners"],
    queryFn: async () =>
      account ? (await listResources(api, account, { limit: 1000 })).items : [],
    enabled: kinds.isSuccess,
  });
}

/** The servers an account's new databases can go on, the default first. */
export function usePlacements(account: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["databases", "placements", account],
    queryFn: async () =>
      (await unwrap(api.GET("/api/v1/databases/placements", { params: { query: { account } } })))
        .servers ?? [],
    enabled: account !== "",
  });
}

/**
 * Makes a database for an account on a server it may use, which for the
 * account's own people are servers they can't open themselves: the shared
 * ones and the account's own. Everything else is on the full form.
 */
function NewDatabase() {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const kinds = useDatabaseKinds();
  const engines = useEngines();
  const accounts = useAccounts();
  const [account, setAccount] = useState("");
  const [server, setServer] = useState("");
  const [name, setName] = useState("");
  const [id] = useState(() => newResourceID("db"));
  const only = accounts.data?.length === 1 ? (accounts.data[0]?.id ?? "") : "";
  const owner = account || only;
  const places = usePlacements(owner);
  const chosen = places.data?.find((p) => p.id === server) ?? places.data?.[0];
  const slug = String(
    (accounts.data?.find((a) => a.id === owner)?.spec as { slug?: string } | undefined)?.slug ?? "",
  );
  const prefix = chosen?.shared && slug ? `${slug}_` : "";
  const change = useChange({ onApplied: () => void navigate({ to: paths.database(id) }) });
  if (accounts.isPending || kinds.isPending) {
    return <Skeleton className="h-48 w-full" />;
  }
  if (accounts.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("databases.new.accountsFailed"))}
        error={accounts.error}
        headingLevel={1}
        onRetry={() => void accounts.refetch()}
      />
    );
  }
  const nameError =
    name === "" || namePattern.test(name)
      ? prefix && name !== "" && !name.startsWith(prefix)
        ? intl.formatMessage(m("databases.new.namePrefix"), { prefix })
        : undefined
      : intl.formatMessage(m("databases.new.nameInvalid"));
  const ready = owner !== "" && chosen !== undefined && name !== "" && nameError === undefined;
  const title = (p: Placement) =>
    intl.formatMessage(m(p.shared ? "databases.new.shared" : "databases.new.dedicated"), {
      name: p.name,
      engine: intl.formatMessage(m("databases.server.engineVersion"), {
        engine: engineName(intl, engines.data ?? [], p.engine),
        version: p.version,
      }),
    });
  const header = (
    <header className="flex flex-col gap-1">
      <h1 className="font-semibold text-2xl">{intl.formatMessage(m("databases.new.title"))}</h1>
      <p className="text-muted-foreground">{intl.formatMessage(m("databases.new.description"))}</p>
    </header>
  );
  if (accounts.data.length === 0) {
    return (
      <div className="mx-auto flex max-w-2xl flex-col gap-6">
        {header}
        <NoAccountYet
          icon={Database}
          title={intl.formatMessage(m("databases.new.noAccount"))}
          help={intl.formatMessage(m("databases.new.noAccountHelp"))}
          ask={intl.formatMessage(m("databases.new.noAccountAsk"))}
          open={intl.formatMessage(m("databases.new.openAccount"))}
        />
      </div>
    );
  }
  return (
    <div className="mx-auto flex max-w-2xl flex-col gap-6">
      {header}
      {accounts.data.length > 1 ? (
        <Field label={intl.formatMessage(m("databases.new.account"))}>
          {(control) => (
            <Select
              value={account}
              onValueChange={(v) => {
                setAccount(v);
                setServer("");
              }}
            >
              <SelectTrigger {...control} className="max-w-md">
                <SelectValue placeholder={intl.formatMessage(m("databases.new.chooseAccount"))} />
              </SelectTrigger>
              <SelectContent>
                {(accounts.data ?? []).map((a) => (
                  <SelectItem key={a.id} value={a.id}>
                    {String((a.spec as { name?: string; slug?: string }).name ?? a.id)}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          )}
        </Field>
      ) : null}
      {owner === "" ? null : places.isPending ? (
        <Skeleton className="h-16 w-full" />
      ) : places.isError ? (
        <ErrorState
          title={intl.formatMessage(m("databases.new.placesFailed"))}
          error={places.error}
          onRetry={() => void places.refetch()}
        />
      ) : places.data.length === 0 ? (
        <EmptyState
          icon={Database}
          title={intl.formatMessage(m("databases.new.noServers"))}
          description={intl.formatMessage(m("databases.new.noServersHelp"))}
        />
      ) : (
        <>
          <Field
            label={intl.formatMessage(m("databases.new.server"))}
            description={intl.formatMessage(m("databases.new.serverHelp"))}
          >
            {(control) => (
              <Select value={chosen?.id ?? ""} onValueChange={setServer}>
                <SelectTrigger {...control} className="max-w-md">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {places.data.map((p) => (
                    <SelectItem key={p.id} value={p.id}>
                      {title(p)}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}
          </Field>
          <Field
            label={intl.formatMessage(m("databases.new.name"))}
            description={
              prefix
                ? intl.formatMessage(m("databases.new.namePrefix"), { prefix })
                : intl.formatMessage(m("databases.new.nameHelp"))
            }
            error={nameError}
          >
            {(control) => (
              <Input
                {...control}
                value={name}
                placeholder={`${prefix}shop`}
                onChange={(e) => setName(e.target.value.trim())}
                spellCheck={false}
                translate="no"
                className="max-w-md font-mono"
              />
            )}
          </Field>
        </>
      )}
      <div className="flex flex-wrap items-center gap-3">
        <Button
          disabled={!ready}
          onClick={() => {
            const kind = kinds.database;
            if (!kind || !chosen) {
              return;
            }
            change.start(intl.formatMessage(m("databases.new.create"), { name }), undefined, {
              send: (options) =>
                createResource(
                  api,
                  kind,
                  {
                    id,
                    spec: { server: chosen.id, name },
                    scope: { level: "account", id: owner },
                  },
                  options,
                ),
            });
          }}
        >
          <Database aria-hidden="true" />
          {intl.formatMessage(m("databases.new.button"))}
        </Button>
        <Link to={`${paths.databases}/new`} className="text-primary text-sm hover:underline">
          {intl.formatMessage(m("databases.new.allSettings"))}
        </Link>
      </div>
      {change.dialog}
    </div>
  );
}

export default function NewDatabaseScreen() {
  return (
    <DatabasesMessages>
      <NewDatabase />
    </DatabasesMessages>
  );
}
