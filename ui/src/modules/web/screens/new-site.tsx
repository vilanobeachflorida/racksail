import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { ArrowLeft, FolderUp, GitBranch, Globe, PencilLine, Store } from "lucide-react";
import { type FormEvent, type ReactNode, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { NoAccountYet } from "@/app/identity/no-account";
import { createResource, listResources } from "@/app/screens/resources/api";
import { newResourceID } from "@/app/screens/resources/ids";
import { useKinds } from "@/app/screens/resources/kinds";
import { isForbidden } from "@/app/screens/resources/queries";
import { ChangeDialog, useChangeFlow } from "@/app/settings/change-flow";
import { Button } from "@/design/components/ui/button";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { cn } from "@/lib/utils";
import {
  runtimeOfStack,
  type SiteSpec,
  type Stack,
  siteKind,
  usePresets,
  useRuntimeLines,
  useWebKind,
} from "../api";
import { m } from "../messages";
import { withScreenMessages } from "../parts";
import { CatalogApps } from "./catalog-apps";

type Source = "git" | "upload" | "direct" | "catalog";

/** The stacks people pick from, simplest first. */
const stacks: Stack[] = [
  "static",
  "php",
  "node",
  "python",
  "ruby",
  "bun",
  "deno",
  "apache",
  "container",
];

const namePattern = /^[a-z][a-z0-9-]{0,31}$/;
const domainPattern = /^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$/;

/** A site's short name from its domain: shop.example.com becomes shop. */
function nameFrom(domain: string): string {
  const first = domain.split(".")[0] ?? "";
  return first
    .replace(/[^a-z0-9-]/g, "")
    .replace(/^[^a-z]+/, "")
    .slice(0, 32);
}

function SourceChoice({
  icon: Icon,
  title,
  description,
  selected,
  onSelect,
}: {
  icon: typeof GitBranch;
  title: ReactNode;
  description: ReactNode;
  selected: boolean;
  onSelect: () => void;
}) {
  return (
    <button
      type="button"
      onClick={onSelect}
      aria-pressed={selected}
      className={cn(
        "flex items-start gap-3 rounded-lg border bg-card p-4 text-start hover:bg-accent focus-visible:focus-ring",
        selected ? "border-primary ring-1 ring-primary" : "border-border",
      )}
    >
      <Icon className="mt-0.5 size-5 shrink-0 text-muted-foreground" aria-hidden="true" />
      <span className="flex flex-col gap-0.5">
        <span className="font-medium">{title}</span>
        <span className="text-muted-foreground text-sm">{description}</span>
      </span>
    </button>
  );
}

/**
 * Adds a site in two steps: where its files come from, then its address
 * and what it runs on. The change preview shows what happens before it
 * does, and the new site opens once it is made.
 */
function NewSite() {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const kind = useWebKind(siteKind);
  const kinds = useKinds();
  const lines = useRuntimeLines();
  const presets = usePresets();
  const [step, setStep] = useState<1 | 2>(1);
  const [source, setSource] = useState<Source>("git");
  const [domain, setDomain] = useState("");
  const [name, setName] = useState("");
  const [named, setNamed] = useState(false);
  const [framework, setFramework] = useState("auto");
  const [stack, setStack] = useState<Stack>("static");
  const [version, setVersion] = useState("");
  const [url, setURL] = useState("");
  const [branch, setBranch] = useState("");
  const [account, setAccount] = useState("");
  const [newID, setNewID] = useState("");
  const flow = useChangeFlow({
    onApplied: () => void navigate({ to: `/web/sites/${newID}` }),
  });

  const accountKind = kinds.data?.find((k) => k.name === "core.account");
  const accounts = useQuery({
    queryKey: ["resources", "core.account", "web-owners"],
    queryFn: () =>
      listResources(api, accountKind as NonNullable<typeof accountKind>, { limit: 1000 }),
    enabled: accountKind !== undefined,
  });
  const accountChoices = accounts.data?.items ?? [];
  // Someone who may not list the accounts has none to give a site either.
  const noAccount =
    (accounts.isSuccess && accountChoices.length === 0) ||
    (accounts.isError && isForbidden(accounts.error));
  const chosenAccount =
    account || (accountChoices.length === 1 ? (accountChoices[0]?.id ?? "") : "");

  const preset = presets.data?.presets?.find((p) => p.id === framework);
  const effectiveStack: Stack = preset ? (preset.stack as Stack) : stack;
  const runtime = preset?.runtime || runtimeOfStack(lines.data, effectiveStack);
  const runtimeInfo = lines.data?.runtimes?.find((r) => r.name === runtime);
  const defaultVersion = runtimeInfo?.lines?.find((l) => l.default)?.version ?? "";
  const chosenVersion = version || defaultVersion;

  const problems = useMemo(() => {
    const out: Record<string, string> = {};
    if (!domainPattern.test(domain)) {
      out.domain = intl.formatMessage(m("web.new.domainInvalid"));
    }
    if (!namePattern.test(name)) {
      out.name = intl.formatMessage(m("web.new.nameInvalid"));
    }
    if (source === "git" && !/^(https:\/\/|ssh:\/\/|[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:)/.test(url)) {
      out.url = intl.formatMessage(m("web.new.urlInvalid"));
    }
    if (!chosenAccount) {
      out.account = intl.formatMessage(m("web.new.accountMissing"));
    }
    return out;
  }, [domain, name, source, url, chosenAccount, intl]);

  if (!kind) {
    return null;
  }

  const accountPicker =
    accountChoices.length > 1 ? (
      <Field label={intl.formatMessage(m("web.new.account"))} check={problems.account}>
        <Select value={account} onValueChange={setAccount}>
          <SelectTrigger>
            <SelectValue placeholder={intl.formatMessage(m("web.new.accountPick"))} />
          </SelectTrigger>
          <SelectContent>
            {accountChoices.map((a) => (
              <SelectItem key={a.id} value={a.id}>
                {String((a.spec as { name?: string; slug?: string }).name ?? a.id)}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </Field>
    ) : null;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    // Until the accounts load, or while they can't, there's none to give it.
    if (!chosenAccount) {
      return;
    }
    const id = newID || newResourceID(kind.prefix);
    setNewID(id);
    const spec: SiteSpec = {
      name,
      domains: [{ name: domain }],
      ...(framework === "auto" && source !== "direct" ? { framework: "auto" } : {}),
      ...(preset ? { framework: preset.id } : { stack: effectiveStack }),
      ...(runtime && chosenVersion ? { runtime: { version: chosenVersion } } : {}),
      source: {
        type: source === "catalog" ? "direct" : source,
        ...(source === "git" ? { git: { url, ...(branch ? { branch } : {}) } } : {}),
      },
    };
    void flow.preview((dryRun) =>
      createResource(
        api,
        kind,
        { id, spec, scope: { level: "account", id: chosenAccount } },
        { dryRun },
      ),
    );
  };

  return (
    <div className="mx-auto flex max-w-2xl flex-col gap-6">
      <div className="flex flex-col gap-1">
        <Link
          activeOptions={{ exact: true }}
          to="/web"
          className="flex w-fit items-center gap-1 text-muted-foreground text-sm hover:text-foreground"
        >
          <ArrowLeft className="size-4 rtl:rotate-180" aria-hidden="true" />
          {intl.formatMessage(m("web.new.back"))}
        </Link>
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m("web.new.title"))}</h1>
        <p className="text-muted-foreground">
          {intl.formatMessage(
            step === 1
              ? m("web.new.sourceHelp")
              : source === "catalog"
                ? m("web.new.catalogStepHelp")
                : m("web.new.detailsHelp"),
          )}
        </p>
      </div>

      {/* What the second step offers loads with the first; someone who may
          not list the accounts is offered none, which is no failure. */}
      {accounts.isError && !isForbidden(accounts.error) ? (
        <ErrorState
          title={intl.formatMessage(m("web.new.accountsFailed"))}
          error={accounts.error}
          onRetry={() => void accounts.refetch()}
        />
      ) : null}
      {lines.isError ? (
        <ErrorState
          title={intl.formatMessage(m("web.new.linesFailed"))}
          error={lines.error}
          onRetry={() => void lines.refetch()}
        />
      ) : null}
      {presets.isError ? (
        <ErrorState
          title={intl.formatMessage(m("web.new.presetsFailed"))}
          error={presets.error}
          onRetry={() => void presets.refetch()}
        />
      ) : null}

      {noAccount ? (
        <NoAccountYet
          icon={Globe}
          title={intl.formatMessage(m("web.new.noAccount"))}
          help={intl.formatMessage(m("web.new.noAccountHelp"))}
          ask={intl.formatMessage(m("web.new.noAccountAsk"))}
          open={intl.formatMessage(m("web.new.openAccount"))}
        />
      ) : step === 1 ? (
        <div className="flex flex-col gap-4">
          <div className="grid gap-3 sm:grid-cols-2">
            <SourceChoice
              icon={GitBranch}
              title={intl.formatMessage(m("web.new.git"))}
              description={intl.formatMessage(m("web.new.gitHelp"))}
              selected={source === "git"}
              onSelect={() => setSource("git")}
            />
            <SourceChoice
              icon={FolderUp}
              title={intl.formatMessage(m("web.new.upload"))}
              description={intl.formatMessage(m("web.new.uploadHelp"))}
              selected={source === "upload"}
              onSelect={() => setSource("upload")}
            />
            <SourceChoice
              icon={PencilLine}
              title={intl.formatMessage(m("web.new.direct"))}
              description={intl.formatMessage(m("web.new.directHelp"))}
              selected={source === "direct"}
              onSelect={() => setSource("direct")}
            />
            <SourceChoice
              icon={Store}
              title={intl.formatMessage(m("web.new.catalog"))}
              description={intl.formatMessage(m("web.new.catalogHelp"))}
              selected={source === "catalog"}
              onSelect={() => setSource("catalog")}
            />
          </div>
          <div className="flex justify-end">
            <Button onClick={() => setStep(2)}>{intl.formatMessage(m("web.new.next"))}</Button>
          </div>
        </div>
      ) : source === "catalog" ? (
        <CatalogApps
          account={chosenAccount}
          accountPicker={accountPicker}
          onBack={() => setStep(1)}
          onInstalled={() => void navigate({ to: "/web" })}
        />
      ) : (
        <Form className="flex flex-col gap-5" onSubmit={submit}>
          <Field
            label={intl.formatMessage(m("web.new.domain"))}
            description={intl.formatMessage(m("web.new.domainHelp"))}
            check={problems.domain}
          >
            <Input
              value={domain}
              autoFocus
              inputMode="url"
              autoComplete="off"
              spellCheck={false}
              placeholder="shop.example.com"
              translate="no"
              onChange={(e) => {
                const v = e.target.value.trim().toLowerCase();
                setDomain(v);
                if (!named) {
                  setName(nameFrom(v));
                }
              }}
            />
          </Field>
          <Field
            label={intl.formatMessage(m("web.new.name"))}
            description={intl.formatMessage(m("web.new.nameHelp"))}
            check={problems.name}
          >
            <Input
              value={name}
              autoComplete="off"
              spellCheck={false}
              onChange={(e) => {
                setName(e.target.value.trim().toLowerCase());
                setNamed(true);
              }}
            />
          </Field>
          {accountPicker}
          {source === "git" ? (
            <div className="grid gap-4 sm:grid-cols-[1fr_12rem]">
              <Field
                label={intl.formatMessage(m("web.new.url"))}
                description={intl.formatMessage(m("web.new.urlHelp"))}
                check={problems.url}
              >
                <Input
                  value={url}
                  autoComplete="off"
                  spellCheck={false}
                  placeholder="git@github.com:example/site.git"
                  translate="no"
                  onChange={(e) => setURL(e.target.value.trim())}
                />
              </Field>
              <Field label={intl.formatMessage(m("web.new.branch"))}>
                <Input
                  value={branch}
                  placeholder="main"
                  translate="no"
                  spellCheck={false}
                  onChange={(e) => setBranch(e.target.value.trim())}
                />
              </Field>
            </div>
          ) : null}
          <Field
            label={intl.formatMessage(m("web.new.framework"))}
            description={intl.formatMessage(
              source === "direct" ? m("web.new.frameworkDirectHelp") : m("web.new.frameworkHelp"),
            )}
          >
            <Select value={framework} onValueChange={setFramework}>
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="auto">
                  {intl.formatMessage(
                    source === "direct" ? m("web.new.frameworkNone") : m("web.new.frameworkAuto"),
                  )}
                </SelectItem>
                {(presets.data?.presets ?? []).map((p) => (
                  <SelectItem key={p.id} value={p.id}>
                    {p.title}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </Field>
          {preset ? null : (
            <Field
              label={intl.formatMessage(m("web.new.stack"))}
              description={intl.formatMessage(m("web.new.stackHelp"))}
            >
              <Select value={stack} onValueChange={(v) => setStack(v as Stack)}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {stacks.map((s) => (
                    <SelectItem key={s} value={s}>
                      {intl.formatMessage(m("web.stack.name"), { stack: s })}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
          )}
          {runtimeInfo && (runtimeInfo.lines?.length ?? 0) > 1 ? (
            <Field
              label={intl.formatMessage(m("web.new.version"), { runtime: runtimeInfo.title })}
              description={intl.formatMessage(m("web.new.versionHelp"))}
            >
              <Select value={chosenVersion} onValueChange={setVersion}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {(runtimeInfo.lines ?? []).map((l) => (
                    <SelectItem key={l.version} value={l.version}>
                      {intl.formatMessage(m("web.new.line"), {
                        runtime: runtimeInfo.title,
                        version: l.version,
                        recommended: l.default ? "yes" : "no",
                        eol: l.eol ?? "",
                      })}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
          ) : null}
          <div className="flex flex-wrap justify-between gap-2">
            <Button type="button" variant="ghost" onClick={() => setStep(1)}>
              {intl.formatMessage(m("web.new.previous"))}
            </Button>
            <Button type="submit" busy={flow.busy}>
              {intl.formatMessage(m("web.new.review"))}
            </Button>
          </div>
        </Form>
      )}
      <ChangeDialog flow={flow} />
    </div>
  );
}

export default withScreenMessages(NewSite);
