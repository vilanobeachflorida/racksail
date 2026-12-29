import { useIntl } from "react-intl";
import { Sheet, SheetContent, SheetTitle } from "@/design/components/ui/dialog";
import { BrandLogo } from "./brand";
import { messages } from "./messages";
import { useShell } from "./shell-state";
import { NavLinks } from "./sidebar";

/** The navigation on phones: a sheet from the start edge, opened from the top bar. */
export default function MobileNav() {
  const intl = useIntl();
  const shell = useShell();
  return (
    <Sheet open={shell.navOpen} onOpenChange={shell.setNavOpen}>
      <SheetContent side="start" className="flex flex-col gap-4" aria-describedby={undefined}>
        <SheetTitle className="flex items-center gap-2">
          <BrandLogo full named />
        </SheetTitle>
        <nav
          aria-label={intl.formatMessage(messages.navLabel)}
          className="flex min-h-0 flex-1 flex-col"
        >
          <NavLinks big onNavigate={() => shell.setNavOpen(false)} />
        </nav>
      </SheetContent>
    </Sheet>
  );
}
