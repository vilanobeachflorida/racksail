import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Progress } from "@/design/components/ui/progress";
import { useApi } from "@/lib/api/context";
import { messageIds } from "@/lib/messages";
import { ScreenMessages } from "../screens/catalog";
import { getWizard, stateOf, stepsOf, wizardKey } from "./api";
import type catalog from "./messages/en.json";

// The card's own catalog holds only its words; the wizard's load with it.
const id = messageIds<typeof catalog>();
const m = {
  cardTitle: id("onboarding.cardTitle"),
  cardDescription: id("onboarding.cardDescription"),
  cardProgress: id("onboarding.cardProgress"),
  cardStart: id("onboarding.cardStart"),
  cardContinue: id("onboarding.cardContinue"),
};

function SetupCardBody() {
  const intl = useIntl();
  const api = useApi();
  const wizard = useQuery({ queryKey: wizardKey, queryFn: () => getWizard(api), retry: false });
  if (!wizard.data || wizard.data.finished) {
    return null;
  }
  const steps = stepsOf(wizard.data);
  const done = steps.filter((id) => stateOf(wizard.data, id) !== "todo").length;
  return (
    <Card aria-labelledby="setup-card-title">
      <CardHeader>
        <CardTitle id="setup-card-title">{intl.formatMessage(m.cardTitle)}</CardTitle>
        <CardDescription>
          {intl.formatMessage(m.cardDescription, { done, total: steps.length })}
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <Progress
          value={(done / steps.length) * 100}
          aria-label={intl.formatMessage(m.cardProgress)}
        />
        <div>
          <Button asChild>
            <Link to="/welcome">
              {intl.formatMessage(done === 0 ? m.cardStart : m.cardContinue)}
            </Link>
          </Button>
        </div>
      </CardContent>
    </Card>
  );
}

/**
 * The home screen's card that offers the setup wizard until an admin
 * finishes it; nothing shows once it's finished.
 */
export default function SetupCard() {
  return (
    <ScreenMessages catalog="onboarding" fallback={null} optional>
      <SetupCardBody />
    </ScreenMessages>
  );
}
