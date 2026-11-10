import { describe, expect, it, vi } from "vitest";
import { continuable, rememberContinue, takeContinue } from "./continue";

const origin = "https://panel.example.com";
const start =
  "/api/v1/edge/sign-in?publication=pub_1&to=https%3A%2F%2Fmedia.example.org%2F&state=state_x";

function memoryStorage(): Storage {
  const items = new Map<string, string>();
  return {
    get length() {
      return items.size;
    },
    clear: () => items.clear(),
    getItem: (key) => items.get(key) ?? null,
    key: (i) => [...items.keys()][i] ?? null,
    removeItem: (key) => {
      items.delete(key);
    },
    setItem: (key, value) => {
      items.set(key, value);
    },
  };
}

function arrive(hash: string) {
  return { hash, pathname: "/", search: "", origin };
}

describe("continuing after signing in", () => {
  it("only continue to the panel's sign-in to a web interface it guards", () => {
    expect(continuable(start, origin)).toBe(true);
    for (const target of [
      "https://evil.example.com/api/v1/edge/sign-in?x=1",
      "//evil.example.com/api/v1/edge/sign-in?x=1",
      "/api/v1/edge/sign-in",
      "/api/v1/edge/sign-in/../../users?x=1",
      "/api/v1/me?x=1",
      "javascript:alert(1)",
    ]) {
      expect(continuable(target, origin), target).toBe(false);
    }
  });

  it("continue to an app's sign-in with Racksail too", () => {
    expect(continuable("/api/v1/home/oidc/login?id=0a1b2c", origin)).toBe(true);
    for (const target of [
      "/api/v1/home/oidc/login",
      "/api/v1/home/oidc/authorize?client_id=x",
      "/api/v1/home/oidc/login/../../../me?x=1",
      "https://evil.example.com/api/v1/home/oidc/login?id=1",
    ]) {
      expect(continuable(target, origin), target).toBe(false);
    }
  });

  it("remember the place once, and take it out of the address", () => {
    const storage = memoryStorage();
    const history = { state: { key: "k" }, replaceState: vi.fn() };
    rememberContinue(arrive(`#continue=${encodeURIComponent(start)}`), history, storage);
    expect(history.replaceState).toHaveBeenCalledWith({ key: "k" }, "", "/");
    expect(takeContinue(storage, origin)).toBe(start);
    expect(takeContinue(storage, origin)).toBeNull();
  });

  it("forget a place that isn't one to continue to", () => {
    const storage = memoryStorage();
    const history = { state: null, replaceState: vi.fn() };
    rememberContinue(
      arrive(`#continue=${encodeURIComponent("https://evil.example.com/")}`),
      history,
      storage,
    );
    expect(history.replaceState).toHaveBeenCalled();
    expect(takeContinue(storage, origin)).toBeNull();
    // A place stored some other way isn't taken either.
    storage.setItem("racksail.continue", "/api/v1/users");
    expect(takeContinue(storage, origin)).toBeNull();
  });

  it("leave other addresses alone", () => {
    const history = { state: null, replaceState: vi.fn() };
    rememberContinue(arrive("#challenge=abc"), history, memoryStorage());
    expect(history.replaceState).not.toHaveBeenCalled();
    expect(takeContinue(undefined, origin)).toBeNull();
  });
});
