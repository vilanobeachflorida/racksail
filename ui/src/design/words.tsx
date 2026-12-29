import { type ReactNode, useMemo } from "react";
import { createIntl, createIntlCache, type IntlShape, useIntl } from "react-intl";
import { messageIds } from "@/lib/messages";
import { designMessages } from "./messages";
import english from "./messages/en.json";

// The words of the design system's parts that show only on screens, such as
// change previews, forms, tables, charts, the code editor, the terminal and
// job logs, come with those parts rather than with the shell, which keeps
// the first screen within its budget. English is here; the panel loads the
// other languages' translations with its own messages (loadMessages), and
// they go on top of it.

const w = messageIds<typeof english>();

/** The words of the design system's parts that show only on screens. */
export const designWords = {
  tableSearch: w("design.table.search"),
  tableFilters: w("design.table.filters"),
  tableAny: w("design.table.any"),
  tableClearFilters: w("design.table.clearFilters"),
  tableColumns: w("design.table.columns"),
  tableRows: w("design.table.rows"),
  tableBulkActions: w("design.table.bulkActions"),
  tableSelected: w("design.table.selected"),
  tableClearSelection: w("design.table.clearSelection"),
  tableSelectAll: w("design.table.selectAll"),
  tableSelectRow: w("design.table.selectRow"),
  sortedAscending: w("design.table.sortedAscending"),
  sortedDescending: w("design.table.sortedDescending"),
  sortable: w("design.table.sortable"),
  tableNoMatches: w("design.table.noMatches"),
  tableViews: w("design.table.views"),
  tableAllRows: w("design.table.allRows"),
  tableSaveView: w("design.table.saveView"),
  tableDeleteView: w("design.table.deleteView"),
  tableViewName: w("design.table.viewName"),

  chartLegend: w("design.chart.legend"),
  chartEvent: w("design.chart.event"),
  chartEvents: w("design.chart.events"),
  chartTable: w("design.chart.table"),
  chartTime: w("design.chart.time"),
  chartNoValue: w("design.chart.noValue"),

  terminalConnecting: w("design.terminal.connecting"),
  terminalConnected: w("design.terminal.connected"),
  terminalClosed: w("design.terminal.closed"),
  terminalClosedReason: w("design.terminal.closedReason"),
  terminalReconnect: w("design.terminal.reconnect"),
  terminalEnd: w("design.terminal.end"),
  terminalClose: w("design.terminal.close"),
  terminalLeave: w("design.terminal.leave"),
  terminalLink: w("design.terminal.link"),
  terminalLinkOpen: w("design.terminal.linkOpen"),
  terminalLinkCopy: w("design.terminal.linkCopy"),
  terminalCopy: w("design.terminal.copy"),
  terminalCopyNow: w("design.terminal.copyNow"),
  terminalCopied: w("design.terminal.copied"),
  terminalDismiss: w("design.terminal.dismiss"),
  terminalKeys: w("design.terminal.keys"),
  terminalEsc: w("design.terminal.esc"),
  terminalTab: w("design.terminal.tab"),
  terminalInterrupt: w("design.terminal.interrupt"),
  terminalUp: w("design.terminal.up"),
  terminalDown: w("design.terminal.down"),
  terminalLeft: w("design.terminal.left"),
  terminalRight: w("design.terminal.right"),
  terminalPaste: w("design.terminal.paste"),

  codeLeave: w("design.code.leave"),
  codeFind: w("design.code.find"),
  codeReplace: w("design.code.replace"),
  codeNext: w("design.code.next"),
  codePrevious: w("design.code.previous"),
  codeAll: w("design.code.all"),
  codeMatchCase: w("design.code.matchCase"),
  codeRegexp: w("design.code.regexp"),
  codeByWord: w("design.code.byWord"),
  codeReplaceOne: w("design.code.replaceOne"),
  codeReplaceAll: w("design.code.replaceAll"),
  codeClose: w("design.code.close"),
  codeCurrentMatch: w("design.code.currentMatch"),
  codeOnLine: w("design.code.onLine"),
  codeReplacedMatches: w("design.code.replacedMatches"),
  codeReplacedOnLine: w("design.code.replacedOnLine"),
  codeGoToLine: w("design.code.goToLine"),
  codeGo: w("design.code.go"),
  codeDiagnostics: w("design.code.diagnostics"),
  codeNoDiagnostics: w("design.code.noDiagnostics"),
  codeControlCharacter: w("design.code.controlCharacter"),
  codeFoldedLines: w("design.code.foldedLines"),
  codeUnfoldedLines: w("design.code.unfoldedLines"),
  codeTo: w("design.code.to"),
  codeFoldedCode: w("design.code.foldedCode"),
  codeUnfold: w("design.code.unfold"),
  codeFoldLine: w("design.code.foldLine"),
  codeUnfoldLine: w("design.code.unfoldLine"),
  codeCompletions: w("design.code.completions"),
  codeSelectionDeleted: w("design.code.selectionDeleted"),

  previewRisk: w("design.preview.risk"),
  previewDiffOp: w("design.preview.diffOp"),
  previewChangedTo: w("design.preview.changedTo"),
  previewSensitive: w("design.preview.sensitive"),
  previewOp: w("design.preview.op"),
  previewAddedBy: w("design.preview.addedBy"),
  previewFields: w("design.preview.fields"),
  previewDownload: w("design.preview.download"),
  previewDisk: w("design.preview.disk"),
  previewDiskFreed: w("design.preview.diskFreed"),
  previewMemory: w("design.preview.memory"),
  previewEffect: w("design.preview.effect"),
  previewEffectLine: w("design.preview.effectLine"),
  previewFrom: w("design.preview.from"),
  previewDestructive: w("design.preview.destructive"),
  previewState: w("design.preview.state"),
  previewSummary: w("design.preview.summary"),
  previewDownloads: w("design.preview.downloads"),
  previewDiskTotal: w("design.preview.diskTotal"),
  previewMemoryTotal: w("design.preview.memoryTotal"),
  previewConflicts: w("design.preview.conflicts"),
  previewConflict: w("design.preview.conflict"),
  previewRemovesData: w("design.preview.removesData"),
  previewSnapshot: w("design.preview.snapshot"),
  previewResources: w("design.preview.resources"),
  previewServer: w("design.preview.server"),
  previewEffectType: w("design.preview.effectType"),
  previewContributions: w("design.preview.contributions"),
  previewApply: w("design.preview.apply"),
  previewUndo: w("design.preview.undo"),
  previewConfirmTitle: w("design.preview.confirmTitle"),
  previewConfirmBody: w("design.preview.confirmBody"),
  previewConfirmDeletes: w("design.preview.confirmDeletes"),
  previewConfirmRisky: w("design.preview.confirmRisky"),

  jobsFollow: w("design.jobs.follow"),
  jobsNoLog: w("design.jobs.noLog"),
  jobsState: w("design.jobs.state"),
  jobsAttempt: w("design.jobs.attempt"),
  jobsCancel: w("design.jobs.cancel"),
  jobsRetry: w("design.jobs.retry"),
  jobsProgress: w("design.jobs.progress"),
  jobsSteps: w("design.jobs.steps"),
  jobsLog: w("design.jobs.log"),
  jobsTitle: w("design.jobs.title"),
  jobsDescription: w("design.jobs.description"),
  jobsLoadFailed: w("design.jobs.loadFailed"),
  jobsEmpty: w("design.jobs.empty"),
  jobsEmptyBody: w("design.jobs.emptyBody"),
  jobsRunning: w("design.jobs.running"),
  jobsFinished: w("design.jobs.finished"),
  jobsLevel: w("design.jobs.level"),
  jobsActionFailed: w("design.jobs.actionFailed"),

  formRequired: w("design.form.required"),
  formType: w("design.form.type"),
  formMinLength: w("design.form.minLength"),
  formMaxLength: w("design.form.maxLength"),
  formPattern: w("design.form.pattern"),
  formFormat: w("design.form.format"),
  formMinimum: w("design.form.minimum"),
  formMaximum: w("design.form.maximum"),
  formMultipleOf: w("design.form.multipleOf"),
  formEnum: w("design.form.enum"),
  formMinItems: w("design.form.minItems"),
  formMaxItems: w("design.form.maxItems"),
  formUnique: w("design.form.unique"),
  formUnknownField: w("design.form.unknownField"),
  formInvalid: w("design.form.invalid"),
  formUnit: w("design.form.unit"),
  formHideSecret: w("design.form.hideSecret"),
  formShowSecret: w("design.form.showSecret"),
  formRequiredMark: w("design.form.requiredMark"),
  formCreateOnly: w("design.form.createOnly"),
  formItem: w("design.form.item"),
  formRemove: w("design.form.remove"),
  formAdd: w("design.form.add"),
  formSecretUnchanged: w("design.form.secretUnchanged"),
  formChoose: w("design.form.choose"),
  formBadJSON: w("design.form.badJSON"),
  formHasProblems: w("design.form.hasProblems"),
  formAdvanced: w("design.form.advanced"),

  joinedDetails: w("design.joinedDetails"),
};

/** The design system's words: those the shell has and those of its parts that show only on screens. */
export const words = { ...designMessages, ...designWords };

const cache = createIntlCache();
const withWords = new WeakMap<IntlShape, IntlShape>();

/**
 * The person's intl with the words of the design system's parts beneath
 * what it has, so translations win and English fills in the rest.
 */
export function withDesignWords(intl: IntlShape): IntlShape {
  let out = withWords.get(intl);
  if (!out) {
    out = createIntl(
      {
        locale: intl.locale,
        defaultLocale: intl.defaultLocale,
        messages: { ...english, ...(intl.messages as Record<string, string>) },
        onError: intl.onError,
        formats: intl.formats,
        defaultFormats: intl.defaultFormats,
        textComponent: intl.textComponent,
        ...(intl.timeZone ? { timeZone: intl.timeZone } : {}),
      },
      cache,
    );
    withWords.set(intl, out);
  }
  return out;
}

/**
 * What is known of something, one detail after another, such as who made
 * a release, its commit and when, in the catalogs' words: the details left
 * out are those not known. An element among them needs a key.
 */
export function joinDetails(intl: IntlShape, parts: readonly ReactNode[]): ReactNode {
  const known = parts.filter(
    (part) => part !== null && part !== undefined && part !== false && part !== "",
  );
  const design = withDesignWords(intl);
  return known
    .slice(1)
    .reduce<ReactNode>(
      (first, then) =>
        design.formatMessage(designWords.joinedDetails, { first, then }) as ReactNode,
      known[0] ?? "",
    );
}

/** The intl a part of the design system formats its words with. */
export function useDesignIntl(): IntlShape {
  const intl = useIntl();
  return useMemo(() => withDesignWords(intl), [intl]);
}
