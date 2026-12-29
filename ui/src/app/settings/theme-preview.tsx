import { Globe, House, Server, Settings } from "lucide-react";
import { useId, useInsertionEffect, useMemo } from "react";
import { type MessageDescriptor, useIntl } from "react-intl";
import { Sparkline } from "@/design/components/charts/sparkline";
import { Logo } from "@/design/components/mark";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Checkbox, Switch } from "@/design/components/ui/choice";
import { Alert, Badge, Progress } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import { StatTile, StatusDot } from "@/design/components/ui/states";
import { renderScopedCSS } from "@/design/theme/css";
import type { Theme } from "@/design/theme/types";
import { cn, withKeys } from "@/lib/utils";
import { messages } from "../messages";
import { themeMessages as tm } from "../screens/messages";

// The start of a sidebar, with the entry of the page lit.
const entries = [
  { label: messages.navHome, icon: House },
  { label: messages.navHosting, icon: Globe },
  { label: messages.navSystem, icon: Server },
  { label: messages.navSettings, icon: Settings },
];

const series = [3, 5, 4, 6, 8, 7, 9, 12, 10, 13, 12, 15];

/**
 * Real components drawn with a theme inside one element, in light or dark
 * mode, without changing the rest of the page.
 */
export function ThemePreview({
  theme,
  mode,
  highContrast = false,
}: {
  theme: Theme;
  mode: "light" | "dark";
  highContrast?: boolean;
}) {
  const intl = useIntl();
  const t = (d: MessageDescriptor, v?: Record<string, string | number>) => intl.formatMessage(d, v);
  const raw = useId();
  const scope = `rs-preview-${raw.replace(/[^a-zA-Z0-9_-]/g, "")}`;
  const css = useMemo(
    () => renderScopedCSS(theme, `.${scope}`, mode, highContrast),
    [theme, scope, mode, highContrast],
  );
  useInsertionEffect(() => {
    const style = document.createElement("style");
    style.textContent = css;
    document.head.append(style);
    return () => style.remove();
  }, [css]);
  const mark =
    mode === "dark"
      ? "[--mark-ink:var(--rs-text)] [--mark-sea:var(--rs-brand)]"
      : "[--mark-ink:var(--rs-brand)] [--mark-sea:var(--rs-focus)]";
  // A picture of the theme: its sample controls do nothing, so they take
  // no focus and no clicks, and the picture is named as a whole.
  return (
    <div
      role="img"
      aria-label={t(tm.themePreviewLabel, { mode })}
      className={`${scope} ${mark} overflow-hidden rounded-lg border border-border bg-background font-sans text-foreground`}
      style={{ colorScheme: mode }}
    >
      <div inert>
        <div className="flex h-12 items-center gap-2 border-border border-b bg-card px-3">
          <Logo className="h-8" />
          <span className="ms-auto text-muted-foreground text-xs">{t(tm.themePreviewSample)}</span>
        </div>
        <div className="flex">
          <ul className="hidden w-32 shrink-0 flex-col gap-px border-border border-e bg-card p-2 text-xs sm:flex">
            {entries.map(({ label, icon: Icon }, i) => (
              <li
                key={label.id}
                className={cn(
                  "flex items-center gap-2 rounded-md px-2 py-1.5",
                  i === 0 && "bg-primary-subtle font-medium",
                )}
              >
                <Icon
                  className={cn("size-4 shrink-0", i > 0 && "text-muted-foreground")}
                  aria-hidden="true"
                />
                {t(label)}
              </li>
            ))}
          </ul>
          <div className="flex min-w-0 flex-1 flex-col gap-4 p-4">
            <div className="flex flex-col gap-1">
              <p className="font-semibold text-xl">{t(tm.themePreviewHeading)}</p>
              <p className="text-muted-foreground text-sm">{t(tm.themePreviewBody)}</p>
            </div>
            <div className="grid gap-3 sm:grid-cols-2">
              <StatTile
                label={t(tm.themePreviewRequests)}
                value={intl.formatNumber(12480)}
                delta={intl.formatNumber(0.12, { style: "percent", signDisplay: "always" })}
                trend="up-good"
                chart={<Sparkline values={series} label={t(tm.themePreviewRequests)} />}
              />
              <Card className="gap-2">
                <CardHeader>
                  <CardTitle className="text-sm">{t(tm.themePreviewServices)}</CardTitle>
                </CardHeader>
                <CardContent className="flex flex-col gap-1.5">
                  <StatusDot status="ok" label={t(tm.themePreviewServiceWeb)} />
                  <StatusDot status="warning" label={t(tm.themePreviewServiceMail)} />
                  <StatusDot status="error" label={t(tm.themePreviewServiceBackups)} />
                </CardContent>
              </Card>
            </div>
            <div className="flex flex-wrap gap-2">
              <Button>{t(tm.themePreviewPrimary)}</Button>
              <Button variant="outline">{t(tm.themePreviewSecondary)}</Button>
              <Button variant="destructive">{t(tm.themePreviewDanger)}</Button>
              <Button variant="link">{t(tm.themePreviewLink)}</Button>
            </div>
            <div className="flex flex-wrap gap-2">
              <Badge variant="success">{t(tm.themePreviewBadge, { tone: "success" })}</Badge>
              <Badge variant="warning">{t(tm.themePreviewBadge, { tone: "warning" })}</Badge>
              <Badge variant="danger">{t(tm.themePreviewBadge, { tone: "danger" })}</Badge>
              <Badge variant="info">{t(tm.themePreviewBadge, { tone: "info" })}</Badge>
              <Badge variant="brand">{t(messages.name)}</Badge>
            </div>
            <div className="grid gap-3 sm:grid-cols-2">
              <Field label={t(tm.themePreviewField)} description={t(tm.themePreviewFieldHelp)}>
                <Input defaultValue="example.com" />
              </Field>
              <div className="flex flex-col justify-end gap-3">
                <div className="flex items-center gap-2 text-sm">
                  <Checkbox defaultChecked aria-label={t(tm.themePreviewOption)} />
                  {t(tm.themePreviewOption)}
                </div>
                <div className="flex items-center gap-2 text-sm">
                  <Switch defaultChecked aria-label={t(tm.themePreviewToggle)} />
                  {t(tm.themePreviewToggle)}
                </div>
              </div>
            </div>
            <Progress value={64} aria-label={t(tm.themePreviewProgress)} />
            <Alert tone="warning" title={t(tm.themePreviewAlertTitle)}>
              {t(tm.themePreviewAlertBody)}
            </Alert>
            <ul className="flex flex-wrap gap-1.5" aria-label={t(tm.themeChart)}>
              {withKeys(theme.tokens[mode].chart, (color) => color).map(([key, color], i) => (
                <li
                  key={key}
                  className="h-4 w-8 rounded-sm"
                  title={color}
                  style={{ backgroundColor: `var(--rs-chart${i + 1})` }}
                />
              ))}
            </ul>
            <div
              data-critical=""
              className="critical-area rounded-md border-2 border-critical-danger p-3 text-sm"
            >
              <p className="font-semibold text-critical-danger">{t(tm.themePreviewProtected)}</p>
              <p>{t(tm.themePreviewProtectedBody)}</p>
            </div>
          </div>
        </div>
      </div>
    </div>
  );
}
