import { useQuery } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { Component, type ReactNode } from "react";
import { describe, expect, it } from "vitest";
import { allowConsole, takeConsole } from "./console";
import { Providers } from "./render";

/** Says something on the console, as the code a test runs does. */
function say(level: "error" | "warn", ...args: unknown[]) {
  // biome-ignore lint/suspicious/noConsole: these tests are of what is said on the console
  console[level](...args);
}

function Repeats() {
  return (
    <ul>
      {["a", "a"].map((v) => (
        <li key={v}>{v}</li>
      ))}
    </ul>
  );
}

function Nothing() {
  const answer = useQuery({ queryKey: ["nothing"], queryFn: async () => undefined });
  return <p>{answer.isError ? "failed" : "waiting"}</p>;
}

function Broken(): never {
  throw new Error("the part broke");
}

class Boundary extends Component<{ children: ReactNode }, { failed: boolean }> {
  override state = { failed: false };
  static getDerivedStateFromError() {
    return { failed: true };
  }
  override render() {
    return this.state.failed ? <p>failed</p> : this.props.children;
  }
}

describe("what tests say on the console", () => {
  it("is kept as errors and warnings, to fail the test", () => {
    say("error", "an error");
    say("warn", "a warning with %d part", 1);
    expect(takeConsole()).toEqual([
      "console.error: an error",
      "console.warn: a warning with 1 part",
    ]);
  });

  it("isn't kept when the test allowed it", () => {
    allowConsole(/expected/);
    say("error", "this was expected");
    say("warn", "so was this, as expected");
    expect(takeConsole()).toEqual([]);
  });

  it("is allowed for one test only", () => {
    say("error", "this was expected");
    expect(takeConsole()).toEqual(["console.error: this was expected"]);
  });

  it("takes in a list whose keys repeat", () => {
    render(<Repeats />);
    expect(takeConsole()).toEqual([expect.stringMatching(/two children with the same key, `a`/)]);
  });

  it("takes in a query that answers nothing", async () => {
    render(
      <Providers>
        <Nothing />
      </Providers>,
    );
    expect(await screen.findByText("failed")).toBeInTheDocument();
    expect(takeConsole()).toEqual([expect.stringMatching(/Query data cannot be undefined/)]);
  });

  it("takes in a part that crashes into its error boundary", () => {
    render(
      <Boundary>
        <Broken />
      </Boundary>,
    );
    expect(screen.getByText("failed")).toBeInTheDocument();
    expect(takeConsole()).toEqual([expect.stringMatching(/the part broke/)]);
  });
});
