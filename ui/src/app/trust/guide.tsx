import { Download } from "lucide-react";
import { type ReactNode, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Field } from "@/design/components/ui/field";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { type Device, devices, thisDevice } from "./device";
import { m } from "./messages";

/** Where the panel answers with the certificate, signed in or not. */
const certificateFile = "/api/v1/edge/authority/file";

/**
 * The link to the certificate. It isn't told to download: a phone and
 * Firefox offer to trust a certificate they open, and only keep one they
 * download.
 */
export function DownloadCertificate({ onClick }: { onClick?: () => void }) {
  const intl = useIntl();
  return (
    <Button asChild className="self-start">
      <a href={certificateFile} onClick={onClick}>
        <Download aria-hidden="true" />
        {intl.formatMessage(m("trust.download"))}
      </a>
    </Button>
  );
}

function Code({ children }: { children: string }) {
  return (
    <code className="break-words rounded-xs bg-muted px-1 font-mono text-xs" translate="no">
      {children}
    </code>
  );
}

const steps = {
  mac: ["trust.mac.open", "trust.mac.find", "trust.mac.trust", "trust.mac.reload"],
  iphone: ["trust.iphone.allow", "trust.iphone.install", "trust.iphone.trust"],
  windows: ["trust.windows.open", "trust.windows.store", "trust.windows.finish"],
  android: ["trust.android.download", "trust.android.find", "trust.android.install"],
  linux: ["trust.linux.chrome", "trust.linux.system"],
  firefox: ["trust.firefox.open", "trust.firefox.trust"],
} as const satisfies Record<Device, readonly string[]>;

/** How to have a device trust the certificate, starting with the device someone is at. */
export function TrustGuide({ name }: { name: string }) {
  const intl = useIntl();
  const [device, setDevice] = useState<Device>(() => thisDevice());
  const values: Record<string, ReactNode> = {
    name,
    address: <Code key="address">chrome://certificate-manager</Code>,
    folder: <Code key="folder">/usr/local/share/ca-certificates</Code>,
    command: <Code key="command">sudo update-ca-certificates</Code>,
  };
  return (
    <div className="flex flex-col gap-4">
      <Field label={intl.formatMessage(m("trust.device"))}>
        <Select value={device} onValueChange={(d) => setDevice(d as Device)}>
          <SelectTrigger className="max-w-xs">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {devices.map((d) => (
              <SelectItem key={d} value={d}>
                {intl.formatMessage(m("trust.deviceName"), { device: d })}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </Field>
      <ol className="flex list-decimal flex-col gap-2 ps-5 text-sm">
        {steps[device].map((id) => (
          <li key={id}>{intl.formatMessage(m(id), values)}</li>
        ))}
      </ol>
      <p className="text-muted-foreground text-xs">
        {intl.formatMessage(m("trust.check"), {
          command: <Code key="command">racksail certificate authority</Code>,
        })}
      </p>
    </div>
  );
}
