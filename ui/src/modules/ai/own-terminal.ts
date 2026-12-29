import { useQueryClient } from "@tanstack/react-query";
import { type Notice, resourceStream } from "@/app/screens/resources/queries";
import { useLiveEvents } from "@/lib/live";
import { statusKey } from "./api";

/*
 * What the dock, which shows the person's assistant terminal, and the page
 * that sets it up both need of it. The page doesn't show the terminal, so
 * this is apart from what loads it.
 */

/** The name the person's open terminal is kept under while the dock shows something else. */
export const keptAs = (id: string) => `ai.terminal:${id}`;

/** Reads the assistant's status again when the panel says the person's terminal changed. */
export function useTerminalUpdates(id: string | undefined) {
  const queryClient = useQueryClient();
  useLiveEvents<Notice>(id ? resourceStream : null, ["notice"], (event) => {
    if (event.data.id === id) {
      void queryClient.invalidateQueries({ queryKey: statusKey });
    }
  });
}
