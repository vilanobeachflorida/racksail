import { type QueryKey, useQueryClient } from "@tanstack/react-query";

/**
 * Sends a change that shows its result before the server confirms it: the
 * query's data changes at once, goes back to what it was if the server
 * refuses, and is fetched again either way, so what's shown ends up
 * matching the server. Use it for safe, reversible changes; risky ones go
 * through the change preview. It works on the query client directly, so
 * the home screen, whose inbox dismisses this way, loads no mutation code.
 */
export function useOptimistic<TData>(queryKey: QueryKey) {
  const queryClient = useQueryClient();
  return async <TResult>(
    update: (current: TData | undefined) => TData | undefined,
    send: () => Promise<TResult>,
  ): Promise<TResult> => {
    await queryClient.cancelQueries({ queryKey });
    const previous = queryClient.getQueryData<TData>(queryKey);
    queryClient.setQueryData<TData>(queryKey, update);
    try {
      return await send();
    } catch (error) {
      queryClient.setQueryData<TData>(queryKey, previous);
      throw error;
    } finally {
      void queryClient.invalidateQueries({ queryKey });
    }
  };
}
