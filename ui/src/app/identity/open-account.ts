import { isOn, useModuleStates } from "@/app/modules";

/**
 * Where an account is opened: with its hosting on the customers' screen
 * while hosting is on, since an account then opens on a plan, and on the
 * accounts' screen, which needs no plan, otherwise.
 */
export function useOpenAccountPath(): string {
  return isOn(useModuleStates(), "hosting") ? "/hosting/open" : "/accounts?new=1";
}
