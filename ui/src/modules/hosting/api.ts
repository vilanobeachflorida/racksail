import { useQuery } from "@tanstack/react-query";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";

export type Customer = Schemas["HostingCustomer"];
export type CustomerSpec = Schemas["HostingCustomerSpec"];
export type Plan = Schemas["HostingPlan"];
export type PlanSpec = Schemas["HostingPlanSpec"];
export type Reseller = Schemas["HostingReseller"];
export type UsageLine = Schemas["HostingUsageLine"];
export type MeterInfo = Schemas["HostingMeterInfo"];
export type Overview = Schemas["HostingOverview"];
export type AccountUsage = Schemas["HostingAccountUsage"];
export type DayValue = Schemas["HostingDayValue"];
export type EmailTemplate = Schemas["HostingEmailTemplate"];
export type BillingConnection = Schemas["HostingBilling"];
export type Account = Schemas["CoreAccount"];
export type CustomerState = "active" | "suspended" | "terminated";
export type Unit = MeterInfo["unit"];

/**
 * The query keys of the module's data. They start with the resources', which
 * every change that ends loads again, since all of it comes from resources.
 */
export const hostingKeys = {
  all: ["resources", "hosting"] as const,
  customers: () => ["resources", "hosting", "customers"] as const,
  customer: (id: string) => ["resources", "hosting", "customer", id] as const,
  customerOf: (account: string) => ["resources", "hosting", "customer-of", account] as const,
  plans: (scope?: string) => ["resources", "hosting", "plans", scope ?? ""] as const,
  plan: (id: string) => ["resources", "hosting", "plan", id] as const,
  resellers: () => ["resources", "hosting", "resellers"] as const,
  reseller: (id: string) => ["resources", "hosting", "reseller", id] as const,
  meters: (scope: string) => ["resources", "hosting", "meters", scope] as const,
  overview: () => ["resources", "hosting", "overview"] as const,
  usage: (account: string, days: number) =>
    ["resources", "hosting", "usage", account, days] as const,
  accounts: () => ["resources", "hosting", "accounts"] as const,
  templates: (scope: string) => ["resources", "hosting", "templates", scope] as const,
  billing: () => ["resources", "hosting", "billing"] as const,
};

/** The largest page the API answers with. */
const page = 1000;

/**
 * Every item of a list, page after page: a business can have more
 * customers than one page holds, and the lists, counts and usage add up
 * all of them.
 */
export async function allPages<T>(
  read: (cursor: string | undefined) => Promise<{ items?: T[] | null; next?: string }>,
): Promise<T[]> {
  const out: T[] = [];
  let cursor: string | undefined;
  do {
    const answer = await read(cursor);
    out.push(...(answer.items ?? []));
    cursor = answer.next || undefined;
  } while (cursor);
  return out;
}

/** A customer's state, active when its spec leaves it out. */
export function customerState(c: Customer): CustomerState {
  return (c.spec.state ?? "active") as CustomerState;
}

export function useCustomers() {
  const api = useApi();
  return useQuery({
    queryKey: hostingKeys.customers(),
    queryFn: () =>
      allPages((cursor) =>
        unwrap(
          api.GET("/api/v1/hosting/customers", {
            params: { query: { limit: page, ...(cursor ? { cursor } : {}) } },
          }),
        ),
      ),
  });
}

export function useCustomer(id: string) {
  const api = useApi();
  return useQuery({
    queryKey: hostingKeys.customer(id),
    queryFn: () => unwrap(api.GET("/api/v1/hosting/customers/{id}", { params: { path: { id } } })),
  });
}

/** An account's customer record, or null when the account has no plan yet. */
export function useCustomerOf(account: string) {
  const api = useApi();
  return useQuery({
    queryKey: hostingKeys.customerOf(account),
    queryFn: async () =>
      (
        await unwrap(
          api.GET("/api/v1/hosting/customers", {
            params: { query: { scope: `account:${account}`, limit: 1 } },
          }),
        )
      ).items?.[0] ?? null,
  });
}

/** Plans: every plan the person may see, or those of one seller. */
export function usePlans(scope?: string) {
  const api = useApi();
  return useQuery({
    queryKey: hostingKeys.plans(scope),
    queryFn: () =>
      allPages((cursor) =>
        unwrap(
          api.GET("/api/v1/hosting/plans", {
            params: {
              query: { ...(scope ? { scope } : {}), limit: page, ...(cursor ? { cursor } : {}) },
            },
          }),
        ),
      ),
  });
}

export function usePlan(id: string, enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: hostingKeys.plan(id),
    queryFn: () => unwrap(api.GET("/api/v1/hosting/plans/{id}", { params: { path: { id } } })),
    enabled,
  });
}

export function useResellers() {
  const api = useApi();
  return useQuery({
    queryKey: hostingKeys.resellers(),
    queryFn: () =>
      allPages((cursor) =>
        unwrap(
          api.GET("/api/v1/hosting/resellers", {
            params: { query: { limit: page, ...(cursor ? { cursor } : {}) } },
          }),
        ),
      ),
  });
}

export function useReseller(id: string, enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: hostingKeys.reseller(id),
    queryFn: () => unwrap(api.GET("/api/v1/hosting/resellers/{id}", { params: { path: { id } } })),
    enabled,
  });
}

/** The meters plans can limit, for plans of the server or of a reseller. */
export function useMeters(scope = "server", enabled = true) {
  const api = useApi();
  return useQuery({
    enabled,
    queryKey: hostingKeys.meters(scope),
    queryFn: async () =>
      (await unwrap(api.GET("/api/v1/hosting/meters", { params: { query: { scope } } }))).meters ??
      [],
    staleTime: 60_000,
  });
}

export function useOverview() {
  const api = useApi();
  return useQuery({
    queryKey: hostingKeys.overview(),
    queryFn: () => unwrap(api.GET("/api/v1/hosting/overview")),
  });
}

/** What an account uses now and the highest of each of the last days, unless enabled is false. */
export function useUsage(account: string, days = 30, enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: hostingKeys.usage(account, days),
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/hosting/accounts/{account}/usage", {
          params: { path: { account }, query: { days } },
        }),
      ),
    enabled: enabled && account !== "",
  });
}

/** The accounts the person may see, by ID, for their names. */
export function useAccounts() {
  const api = useApi();
  return useQuery({
    queryKey: hostingKeys.accounts(),
    queryFn: async () => {
      const list = await allPages((cursor) =>
        unwrap(
          api.GET("/api/v1/core/accounts", {
            params: { query: { limit: page, ...(cursor ? { cursor } : {}) } },
          }),
        ),
      );
      return new Map(list.map((a) => [a.id, a]));
    },
  });
}

export function useTemplates(scope: string) {
  const api = useApi();
  return useQuery({
    queryKey: hostingKeys.templates(scope),
    queryFn: () =>
      allPages((cursor) =>
        unwrap(
          api.GET("/api/v1/hosting/email-templates", {
            params: { query: { scope, limit: page, ...(cursor ? { cursor } : {}) } },
          }),
        ),
      ),
  });
}

export function useBillingConnections() {
  const api = useApi();
  return useQuery({
    queryKey: hostingKeys.billing(),
    queryFn: () =>
      allPages((cursor) =>
        unwrap(
          api.GET("/api/v1/hosting/billing-connections", {
            params: { query: { limit: page, ...(cursor ? { cursor } : {}) } },
          }),
        ),
      ),
  });
}

/** Opens an account on a plan through the provisioning API, as a preview when dryRun is set. */
export async function provision(
  api: ApiClient,
  body: Schemas["HostingProvisionInput"],
  options: { dryRun?: boolean; idempotencyKey?: string },
) {
  return unwrap(
    api.POST("/api/v1/hosting/provisioning/accounts", {
      params: {
        query: options.dryRun ? { dryRun: true } : {},
        header: options.idempotencyKey ? { "Idempotency-Key": options.idempotencyKey } : {},
      },
      body,
    }),
  );
}

/**
 * Removes a reseller with everything it has: its plans, customer emails,
 * notices, billing connections, theme, rules and people, then itself.
 */
export async function removeReseller(
  api: ApiClient,
  id: string,
  options: { dryRun?: boolean; idempotencyKey?: string },
) {
  return unwrap(
    api.POST("/api/v1/hosting/resellers/{id}/removal", {
      params: {
        path: { id },
        query: options.dryRun ? { dryRun: true } : {},
        header: options.idempotencyKey ? { "Idempotency-Key": options.idempotencyKey } : {},
      },
    }),
  );
}
