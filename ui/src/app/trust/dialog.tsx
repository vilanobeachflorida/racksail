import { useIntl } from "react-intl";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { ScreenMessages } from "../screens/catalog";
import { DownloadCertificate, TrustGuide } from "./guide";
import { m } from "./messages";

function Trust({ onOpenChange }: { onOpenChange: (open: boolean) => void }) {
  const intl = useIntl();
  return (
    <Dialog open onOpenChange={onOpenChange}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{intl.formatMessage(m("trust.title"))}</DialogTitle>
          <DialogDescription>{intl.formatMessage(m("trust.help"))}</DialogDescription>
        </DialogHeader>
        <DownloadCertificate />
        {/* What the server is called is for who has signed in. */}
        <TrustGuide name="Racksail on …" />
        <p className="text-muted-foreground text-xs">{intl.formatMessage(m("trust.limits"))}</p>
      </DialogContent>
    </Dialog>
  );
}

/** How to have a device trust the server, for people who haven't signed in yet. */
export default function TrustDialog(props: { onOpenChange: (open: boolean) => void }) {
  return (
    <ScreenMessages catalog="trust" fallback={null}>
      <Trust {...props} />
    </ScreenMessages>
  );
}
