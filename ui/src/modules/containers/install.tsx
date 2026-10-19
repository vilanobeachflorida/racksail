import { useNavigate, useSearch } from "@tanstack/react-router";
import { useState } from "react";
import { useIntl } from "react-intl";
import { isOn, useModuleStates } from "@/app/modules";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import { useKinds } from "@/app/screens/resources/kinds";
import { ModuleOff } from "@/app/screens/resources/layout";
import { Card, CardContent } from "@/design/components/ui/card";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { AppForm } from "./app-form";
import { OwnerField, ownerOf, useOwners } from "./components";
import { messages as m } from "./messages";
import { appKind, emptyDraft, networkKind, type Owner, stackKind } from "./model";
import { StackForm } from "./stack-form";
import { TemplateForm } from "./template-form";

type Source = "image" | "compose" | "template";

function sourceOf(value: unknown): Source {
  return value === "compose" || value === "template" ? value : "image";
}

function Install() {
  const intl = useIntl();
  const navigate = useNavigate();
  const search = useSearch({ strict: false }) as { source?: unknown };
  const [source, setSource] = useState<Source>(() => sourceOf(search.source));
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
  // The server's when the person may see it, else the first account they can.
  const owner = chosen ?? ownerOf(owners[0]?.value ?? "server");
  const back = () => void navigate({ to: "/containers" });
  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-6">
      <div className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m.installTitle)}</h1>
        <p className="text-muted-foreground">{intl.formatMessage(m.installDescription)}</p>
      </div>
      <OwnerField owner={owner} onChange={setChosen} choices={owners} />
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
              <StackForm kind={stack} owner={owner} onCancel={back} />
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

/** /containers/install: a new app from an image or an Unraid template, or a stack from a compose file. */
export default function InstallScreen() {
  return (
    <ScreenMessages>
      <Install />
    </ScreenMessages>
  );
}
