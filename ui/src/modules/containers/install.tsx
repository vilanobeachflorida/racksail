import { useNavigate, useRouterState, useSearch } from "@tanstack/react-router";
import { lazy, Suspense, useState } from "react";
import { useIntl } from "react-intl";
import { isOn, useModuleStates } from "@/app/modules";
import { ScreenSkeleton } from "@/app/screens/catalog";
import { useKinds } from "@/app/screens/resources/kinds";
import { ModuleOff } from "@/app/screens/resources/layout";
import { Card, CardContent } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { AppForm } from "./app-form";
import { ownerOf } from "./components";
import { ContainersScreen } from "./i18n";
import { messages as m } from "./messages";
import { appKind, emptyDraft, networkKind, type Owner, stackKind } from "./model";
import { OwnerField, useOwners } from "./select-fields";
import { TemplateForm } from "./template-form";

// A compose file is written in the code editor, which loads with this form
// when its tab first opens.
const StackForm = lazy(() => import("./stack-form").then((form) => ({ default: form.StackForm })));

type Source = "image" | "compose" | "template";

function sourceOf(value: unknown): Source {
  return value === "compose" || value === "template" ? value : "image";
}

/** Where the form starts: what ?source= asks for, and a compose file for a new stack. */
function askedSource(pathname: string, search: { source?: unknown }): Source {
  if (search.source !== undefined) {
    return sourceOf(search.source);
  }
  return pathname.endsWith("/stacks/new") ? "compose" : "image";
}

function Install() {
  const intl = useIntl();
  const navigate = useNavigate();
  const search = useSearch({ strict: false }) as { source?: unknown; owner?: unknown };
  const pathname = useRouterState({ select: (s) => s.location.pathname });
  const [source, setSource] = useState<Source>(() => askedSource(pathname, search));
  const states = useModuleStates();
  const kinds = useKinds();
  const owners = useOwners();
  const [chosen, setChosen] = useState<Owner | null>(null);
  if (kinds.isPending) {
    return <ScreenSkeleton />;
  }
  const app = kinds.data?.find((k) => k.name === appKind);
  const stack = kinds.data?.find((k) => k.name === stackKind);
  const network = kinds.data?.find((k) => k.name === networkKind);
  if (!isOn(states, "containers") || !app || !stack) {
    return <ModuleOff module="containers" />;
  }
  // The account a link asks for, else the server's when the person may see
  // it, else the first account they can.
  const asked = typeof search.owner === "string" && search.owner !== "" ? search.owner : undefined;
  const owner = chosen ?? ownerOf(asked ?? owners.choices[0]?.value ?? "server");
  const back = () => void navigate({ to: "/containers" });
  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-6">
      <div className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m.installTitle)}</h1>
        <p className="text-muted-foreground">{intl.formatMessage(m.installDescription)}</p>
      </div>
      <OwnerField owner={owner} onChange={setChosen} choices={owners.choices} />
      {owners.error ? (
        <ErrorState
          title={intl.formatMessage(m.ownersFailed)}
          error={owners.error}
          onRetry={owners.retry}
        />
      ) : null}
      <Tabs value={source} onValueChange={(v) => setSource(sourceOf(v))} className="flex flex-col">
        <TabsList aria-label={intl.formatMessage(m.installSources)}>
          <TabsTrigger value="image">{intl.formatMessage(m.fromImage)}</TabsTrigger>
          <TabsTrigger value="compose">{intl.formatMessage(m.fromCompose)}</TabsTrigger>
          <TabsTrigger value="template">{intl.formatMessage(m.fromTemplate)}</TabsTrigger>
        </TabsList>
        <TabsContent value="image">
          <Card>
            <CardContent className="pt-6">
              <AppForm
                kind={app}
                networkKind={network}
                owner={owner}
                initial={emptyDraft()}
                onCancel={back}
              />
            </CardContent>
          </Card>
        </TabsContent>
        <TabsContent value="compose">
          <Card>
            <CardContent className="pt-6">
              <Suspense fallback={<Skeleton className="h-96 w-full" />}>
                <StackForm kind={stack} owner={owner} onCancel={back} />
              </Suspense>
            </CardContent>
          </Card>
        </TabsContent>
        <TabsContent value="template">
          <Card>
            <CardContent className="pt-6">
              <TemplateForm kind={app} networkKind={network} owner={owner} onCancel={back} />
            </CardContent>
          </Card>
        </TabsContent>
      </Tabs>
    </div>
  );
}

/**
 * /containers/install, and the new forms of apps and stacks: a new app
 * from an image or an Unraid template, or a stack from a compose file.
 */
export default function InstallScreen() {
  return (
    <ContainersScreen>
      <Install />
    </ContainersScreen>
  );
}
