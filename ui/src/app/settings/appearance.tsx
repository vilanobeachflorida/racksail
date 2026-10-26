import { Link } from "@tanstack/react-router";
import { Paintbrush } from "lucide-react";
import { useId } from "react";
import { type MessageDescriptor, useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Card, CardDescription, CardHeader, CardTitle } from "@/design/components/ui/card";
import { RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Label } from "@/design/components/ui/field";
import { type Preferences, preferenceOptions } from "@/design/theme/prefs";
import { useTheme } from "@/design/theme/provider";
import { SettingsSections } from "../contributions";
import { useSession } from "../identity/session";
import { messages } from "../messages";
import { panelMessages } from "../screens/messages";
import { PanelThemes } from "./panel-themes";
import { ThemeLayers } from "./theme-layers";

type Option<K extends keyof Preferences> = {
  value: Preferences[K];
  label: string;
  description?: string;
};

function Choice<K extends keyof Preferences>({
  name,
  title,
  description,
  options,
}: {
  name: K;
  title: string;
  description: string;
  options: Option<K>[];
}) {
  const { preferences, setPreferences } = useTheme();
  const id = useId();
  return (
    <Card aria-labelledby={`${id}-title`}>
      <CardHeader>
        <CardTitle id={`${id}-title`}>{title}</CardTitle>
        <CardDescription>{description}</CardDescription>
      </CardHeader>
      <RadioGroup
        aria-labelledby={`${id}-title`}
        value={preferences[name]}
        onValueChange={(v) => setPreferences({ [name]: v } as Partial<Preferences>)}
        className="gap-3"
      >
        {options.map((o) => (
          <div key={o.value} className="flex items-start gap-3">
            <RadioGroupItem id={`${id}-${o.value}`} value={o.value} className="mt-0.5" />
            <div className="flex flex-col gap-0.5">
              <Label htmlFor={`${id}-${o.value}`}>{o.label}</Label>
              {o.description ? (
                <p className="text-muted-foreground text-xs">{o.description}</p>
              ) : null}
            </div>
          </div>
        ))}
      </RadioGroup>
    </Card>
  );
}

/**
 * Personal display settings, the top theme layer: mode, contrast, density,
 * text size and motion, over the themes the server and reseller set. They
 * follow a person who is signed in to every browser.
 */
export default function AppearanceSettings() {
  const intl = useIntl();
  const { session } = useSession();
  const t = (d: MessageDescriptor) => intl.formatMessage(d);
  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-6">
      <div className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{t(messages.appearanceTitle)}</h1>
        <p className="text-muted-foreground">
          {intl.formatMessage(panelMessages.appearanceDescription, {
            kept: session ? "account" : "browser",
          })}
        </p>
      </div>
      <Choice
        name="mode"
        title={t(messages.appearanceMode)}
        description={t(panelMessages.appearanceModeHelp)}
        options={preferenceOptions.mode.map((value) => ({
          value,
          label: t(
            { system: messages.modeSystem, light: messages.modeLight, dark: messages.modeDark }[
              value
            ],
          ),
        }))}
      />
      <Choice
        name="contrast"
        title={t(panelMessages.appearanceContrast)}
        description={t(panelMessages.appearanceContrastHelp)}
        options={preferenceOptions.contrast.map((value) => ({
          value,
          label: t(
            {
              system: panelMessages.contrastSystem,
              standard: panelMessages.contrastStandard,
              high: panelMessages.contrastHigh,
            }[value],
          ),
        }))}
      />
      <Choice
        name="density"
        title={t(panelMessages.appearanceDensity)}
        description={t(panelMessages.appearanceDensityHelp)}
        options={preferenceOptions.density.map((value) => ({
          value,
          label: t(
            {
              theme: panelMessages.densityTheme,
              comfortable: panelMessages.densityComfortable,
              compact: panelMessages.densityCompact,
            }[value],
          ),
        }))}
      />
      <Choice
        name="textSize"
        title={t(panelMessages.appearanceTextSize)}
        description={t(panelMessages.appearanceTextSizeHelp)}
        options={preferenceOptions.textSize.map((value) => ({
          value,
          label: intl.formatMessage(panelMessages.textSizeOption, { size: value }),
        }))}
      />
      <Choice
        name="motion"
        title={t(panelMessages.appearanceMotion)}
        description={t(panelMessages.appearanceMotionHelp)}
        options={preferenceOptions.motion.map((value) => ({
          value,
          label: t(
            {
              system: panelMessages.motionSystem,
              reduce: panelMessages.motionReduce,
              full: panelMessages.motionFull,
            }[value],
          ),
        }))}
      />
      <ThemeLayers />
      <PanelThemes />
      <Card>
        <CardHeader>
          <CardTitle>{t(messages.themeEditorTitle)}</CardTitle>
          <CardDescription>{t(panelMessages.themeEditorTeaser)}</CardDescription>
        </CardHeader>
        <Button asChild variant="outline" className="self-start">
          <Link to="/settings/appearance/theme">
            <Paintbrush aria-hidden="true" />
            {t(panelMessages.themeEditorOpen)}
          </Link>
        </Button>
      </Card>
      <SettingsSections page="appearance" />
    </div>
  );
}
