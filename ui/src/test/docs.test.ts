// @vitest-environment node
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import ts from "typescript";
import { describe, expect, it } from "vitest";
import { trackedFiles } from "../../scripts/tracked.mjs";

const ui = join(dirname(fileURLToPath(import.meta.url)), "..", "..");
const site = join(ui, "..", "docs", "site", "src", "content", "docs");

/**
 * The documentation site's TypeScript that calls the panel's API with
 * types generated from its OpenAPI document, which pages import from
 * ./racksail, by the page and block it is in.
 */
function apiExamples(): { where: string; code: string }[] {
  const out: { where: string; code: string }[] = [];
  for (const page of trackedFiles(site).filter((file) => /\.mdx?$/.test(file))) {
    const blocks = [
      ...readFileSync(join(site, page), "utf8").matchAll(/^```ts\n([\s\S]*?)^```$/gm),
    ];
    blocks.forEach((block, i) => {
      const code = block[1] ?? "";
      if (/from "\.\/racksail"/.test(code)) {
        out.push({ where: `${page}, block ${i + 1}`, code });
      }
    });
  }
  return out;
}

/** What TypeScript finds wrong with a program of the examples, as people would compile them. */
function problems(examples: { where: string; code: string }[]): string[] {
  const dir = join(ui, "docs-examples");
  const files = new Map<string, string>([
    [join(dir, "racksail.d.ts"), 'export type * from "../src/lib/api/schema";\n'],
    ...examples.map((e, i): [string, string] => [join(dir, `example${i}.ts`), e.code]),
  ]);
  const options: ts.CompilerOptions = {
    strict: true,
    noEmit: true,
    skipLibCheck: true,
    target: ts.ScriptTarget.ES2022,
    module: ts.ModuleKind.ESNext,
    moduleResolution: ts.ModuleResolutionKind.Bundler,
    lib: ["lib.es2023.d.ts", "lib.dom.d.ts"],
    types: ["node"],
    typeRoots: [join(ui, "node_modules", "@types")],
  };
  const host = ts.createCompilerHost(options);
  const fileExists = host.fileExists.bind(host);
  const directoryExists = host.directoryExists?.bind(host);
  const readFile = host.readFile.bind(host);
  const getSourceFile = host.getSourceFile.bind(host);
  host.fileExists = (name) => files.has(name) || fileExists(name);
  host.directoryExists = (name) => name === dir || (directoryExists?.(name) ?? true);
  host.readFile = (name) => files.get(name) ?? readFile(name);
  host.getSourceFile = (name, language, ...rest) => {
    const text = files.get(name);
    return text === undefined
      ? getSourceFile(name, language, ...rest)
      : ts.createSourceFile(name, text, language);
  };
  const program = ts.createProgram([...files.keys()], options, host);
  return ts.getPreEmitDiagnostics(program).map((d) => {
    const message = ts.flattenDiagnosticMessageText(d.messageText, "\n");
    const index = d.file ? [...files.keys()].indexOf(d.file.fileName) - 1 : -1;
    const where = examples[index]?.where ?? d.file?.fileName ?? "the program";
    const line =
      d.file && d.start !== undefined ? d.file.getLineAndCharacterOfPosition(d.start).line + 1 : 0;
    return `${where}, line ${line}: ${message}`;
  });
}

describe("the documentation site's TypeScript", () => {
  it("calls the API as its OpenAPI document describes it", { timeout: 60_000 }, () => {
    const examples = apiExamples();
    expect(examples.map((e) => e.where)).toContain("api/clients.md, block 1");
    expect(problems(examples)).toEqual([]);
  });

  it("would say so when an example didn't", { timeout: 60_000 }, () => {
    const wrong = `import createClient from "openapi-fetch";
import type { paths } from "./racksail";
const racksail = createClient<paths>({ baseUrl: "https://panel.example.com:8443" });
await racksail.GET("/api/v1/core/webhookz");
`;
    expect(problems([{ where: "a wrong example", code: wrong }]).join("\n")).toContain(
      "a wrong example, line 4",
    );
  });
});
