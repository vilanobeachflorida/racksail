import { useQuery } from "@tanstack/react-query";
import { RotateCcw, Upload } from "lucide-react";
import { type ChangeEvent, useEffect, useId, useRef, useState } from "react";
import { type MessageDescriptor, useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Card, CardDescription, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Alert } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input, Textarea } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { toast } from "@/design/components/ui/toaster";
import type { Theme } from "@/design/theme/types";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { permits } from "@/lib/api/session";
import { errorMessage } from "@/lib/errors";
import { useSession } from "../identity/session";
import { panelThemeMessages as m } from "../screens/messages";
import { ChangeDialog, useChangeFlow } from "./change-flow";

type ThemeResource = Schemas["CoreTheme"];
type ThemeSpec = Schemas["ThemeSpec"];

/** Whose theme the person sets: the server's for admins, their customers' for resellers. */
function themeOwner(home: { level: string; id?: string } | undefined): string | null {
  if (home?.level === "server") {
    return "server";
  }
  if (home?.level === "reseller" && home.id) {
    return `reseller:${home.id}`;
  }
  return null;
}

/**
 * The theme the panel applies over Racksail's own, for whoever sets it:
 * the server's, which admins set with the custom CSS only they write, or a
 * reseller's, which their customers see. Changing it is a change like any
 * other, previewed before it applies, with undo and the audit log.
 */
export function PanelThemes() {
  const { session } = useSession();
  const owner = themeOwner(session?.user.home);
  if (!session || !owner || !permits(session.permissions, "core.theme.update")) {
    return null;
  }
  return <PanelTheme owner={owner} />;
}

function PanelTheme({ owner }: { owner: string }) {
  const intl = useIntl();
  const api = useApi();
  const t = (d: MessageDescriptor, v?: Record<string, string | number>) => intl.formatMessage(d, v);
  const id = useId();
  const server = owner === "server";
  const fileInput = useRef<HTMLInputElement>(null);
  const [uploading, setUploading] = useState(false);
  const query = useQuery({
    queryKey: ["themes", owner],
    queryFn: async () =>
      (
        await unwrap(
          api.GET("/api/v1/core/themes", { params: { query: { scope: owner, limit: 1 } } }),
        )
      ).items?.[0] ?? null,
  });
  const current: ThemeResource | null = query.data ?? null;
  const flow = useChangeFlow();
  const [brandName, setBrandName] = useState("");
  const [customCSS, setCustomCSS] = useState("");
  const savedBrand = current?.spec.brandName ?? "";
  const savedCSS = current?.spec.customCSS ?? "";
  useEffect(() => setBrandName(savedBrand), [savedBrand]);
  useEffect(() => setCustomCSS(savedCSS), [savedCSS]);

  // A new theme keeps the brand name and custom CSS there were, which the
  // package doesn't have.
  const set = (spec: ThemeSpec) =>
    flow.preview((dryRun) =>
      current
        ? unwrap(
            api.PUT("/api/v1/core/themes/{id}", {
              params: { path: { id: current.id }, query: { dryRun } },
              body: { spec, revision: current.revision },
            }),
          )
        : unwrap(
            api.POST("/api/v1/core/themes", {
              params: { query: { dryRun } },
              body: { scope: scopeOf(owner), spec },
            }),
          ),
    );
  const onUpload = async (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    e.target.value = "";
    if (!file) {
      return;
    }
    setUploading(true);
    try {
      const up = await unwrap(
        api.POST("/api/v1/themes/packages", {
          params: { query: { owner } },
          // The package goes as it is, a zip archive.
          body: file as unknown as string,
          bodySerializer: (body: unknown) => body as Blob,
          headers: { "Content-Type": "application/zip" },
        }),
      );
      await set({
        theme: up.theme,
        files: up.files ?? {},
        ...(savedBrand ? { brandName: savedBrand } : {}),
        ...(server && savedCSS ? { customCSS: savedCSS } : {}),
      });
    } catch (error) {
      toast.error(t(m.uploadFailed, { reason: errorMessage(intl, error) }));
    } finally {
      setUploading(false);
    }
  };
  const update = (change: Partial<ThemeSpec>) => {
    if (current) {
      void set({ ...current.spec, ...change });
    }
  };
  const reset = () => {
    if (!current) {
      return;
    }
    void flow.preview((dryRun) =>
      unwrap(
        api.DELETE("/api/v1/core/themes/{id}", {
          params: { path: { id: current.id }, query: { dryRun, revision: current.revision } },
        }),
      ),
    );
  };

  const shown = current ? (current.spec.theme as Theme) : null;
  return (
    <Card aria-labelledby={`${id}-title`}>
      <CardHeader>
        <CardTitle id={`${id}-title`}>
          {t(m.title, { owner: server ? "server" : "reseller" })}
        </CardTitle>
        <CardDescription>
          {t(m.description, { owner: server ? "server" : "reseller" })}
        </CardDescription>
      </CardHeader>
      {query.isPending ? (
        <Skeleton className="h-16" aria-busy="true" />
      ) : query.isError ? (
        <Alert tone="danger" title={t(m.loadFailed)}>
          {errorMessage(intl, query.error)}
        </Alert>
      ) : (
        <div className="flex flex-col gap-5">
          <p className="text-sm">
            {shown ? t(m.current, { name: shown.name, version: shown.version }) : t(m.none)}
          </p>
          <div className="flex flex-col gap-2">
            <input
              ref={fileInput}
              type="file"
              accept=".zip,application/zip"
              className="hidden"
              tabIndex={-1}
              aria-label={t(m.upload)}
              onChange={(e) => void onUpload(e)}
            />
            <div className="flex flex-wrap gap-2">
              <Button
                variant="outline"
                disabled={uploading || flow.busy}
                onClick={() => fileInput.current?.click()}
              >
                <Upload aria-hidden="true" />
                {t(m.upload)}
              </Button>
              {current ? (
                <Button variant="outline" disabled={flow.busy} onClick={reset}>
                  <RotateCcw aria-hidden="true" />
                  {t(m.reset)}
                </Button>
              ) : null}
            </div>
            <p className="text-muted-foreground text-xs">{t(m.uploadHelp)}</p>
          </div>
          {current ? (
            <Form
              className="flex flex-col gap-2"
              onSubmit={(e) => {
                e.preventDefault();
                update({ brandName: brandName.trim() });
              }}
            >
              <Field label={t(m.brandName)} description={t(m.brandNameHelp)}>
                <Input
                  value={brandName}
                  maxLength={64}
                  onChange={(e) => setBrandName(e.target.value)}
                />
              </Field>
              <Button
                type="submit"
                variant="outline"
                className="self-start"
                disabled={flow.busy || brandName.trim() === savedBrand}
              >
                {t(m.saveBrandName)}
              </Button>
            </Form>
          ) : null}
          {current && server ? (
            <Form
              className="flex flex-col gap-2"
              onSubmit={(e) => {
                e.preventDefault();
                update({ customCSS });
              }}
            >
              <Alert tone="warning">{t(m.customCSSWarning)}</Alert>
              <Field label={t(m.customCSS)} description={t(m.customCSSHelp)}>
                <Textarea
                  value={customCSS}
                  rows={8}
                  spellCheck={false}
                  className="font-mono text-xs"
                  onChange={(e) => setCustomCSS(e.target.value)}
                />
              </Field>
              <Button
                type="submit"
                variant="outline"
                className="self-start"
                disabled={flow.busy || customCSS === savedCSS}
              >
                {t(m.saveCustomCSS)}
              </Button>
            </Form>
          ) : null}
        </div>
      )}
      <ChangeDialog flow={flow} />
    </Card>
  );
}

/** The scope of an owner as the API writes it, such as reseller:<id>. */
function scopeOf(owner: string): Schemas["Scope"] {
  if (owner === "server") {
    return { level: "server" };
  }
  return { level: "reseller", id: owner.slice("reseller:".length) };
}
