import { type ReactNode, useEffect } from "react";
import { Card } from "@/design/components/ui/card";
import { BrandLogo, useBrandName } from "../brand";

/** The panel's frame around the sign-in screens: the brand and a card. */
export function AuthFrame({
  title,
  description,
  children,
  footer,
}: {
  title: ReactNode;
  description?: ReactNode;
  children: ReactNode;
  footer?: ReactNode;
}) {
  // The tab goes by the name of whoever's panel this is, as the frame does.
  const name = useBrandName();
  useEffect(() => {
    document.title = name;
  }, [name]);
  return (
    <div className="flex min-h-dvh flex-col items-center justify-center bg-background px-4 py-10 text-foreground">
      <main className="flex w-full max-w-sm flex-col gap-6">
        <div className="flex items-center justify-center gap-2 font-semibold text-lg">
          <BrandLogo full />
        </div>
        <Card className="gap-6">
          <div className="flex flex-col gap-1">
            <h1 className="font-semibold text-xl">{title}</h1>
            {description ? <p className="text-muted-foreground text-sm">{description}</p> : null}
          </div>
          {children}
        </Card>
        {footer ? <div className="text-center text-muted-foreground text-sm">{footer}</div> : null}
      </main>
    </div>
  );
}
