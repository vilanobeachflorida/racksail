import type { APIRequestContext } from "@playwright/test";

/**
 * Waits until the panel would take a burst of requests from the person the
 * suites act as. racksail dev signs everyone in as the same person, so the
 * browsers of every test share one rate limit; suites that open many
 * screens wait for it here rather than have the panel refuse a screen's
 * requests halfway. A panel that sends no RateLimit headers doesn't limit.
 */
export async function waitForQuota(request: APIRequestContext, wanted = 80): Promise<void> {
  for (;;) {
    const response = await request.get("/api/v1/version");
    const remaining = Number(response.headers()["ratelimit-remaining"]);
    const limit = Number(response.headers()["ratelimit-limit"]);
    // A small limit is waited on until half full, which it always gets to.
    const enough = Number.isNaN(limit) ? wanted : Math.min(wanted, limit / 2);
    if (Number.isNaN(remaining) || remaining >= enough) {
      return;
    }
    // The bucket fills at a steady rate, and RateLimit-Reset says in how
    // many seconds it is full. Asking sooner spends what it gains: browsers
    // that aren't signed in share their address's bucket, which refills by
    // two a second, so two of them asking every second kept it short of
    // half full for good.
    const reset = Number(response.headers()["ratelimit-reset"]);
    await new Promise((resolve) => setTimeout(resolve, 1_000 * (Number.isNaN(reset) ? 1 : Math.max(1, reset))));
  }
}
