import { useEffect, useRef } from "react";
import { useShell } from "@/app/shell-state";
import { type AskDetail, askEvent } from "./ask";
import { LogSelection } from "./log-selection";

/**
 * Hands questions asked from anywhere in the panel to the assistant dock,
 * as the command bar does, which opens it. It shows nothing but the offer
 * to explain lines selected in a log.
 */
export default function AskBridge() {
  const shell = useShell();
  const ask = useRef(shell.ask);
  ask.current = shell.ask;
  useEffect(() => {
    const onAsk = (event: Event) => {
      const detail = (event as CustomEvent<AskDetail>).detail;
      const question = detail?.question;
      if (typeof question === "string" && question.trim() !== "") {
        ask.current(question, typeof detail.excerpt === "string" ? detail.excerpt : undefined);
      }
    };
    window.addEventListener(askEvent, onAsk);
    return () => window.removeEventListener(askEvent, onAsk);
  }, []);
  return <LogSelection />;
}
