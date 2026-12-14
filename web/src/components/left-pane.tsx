"use client";

import React, { useMemo, useState } from "react";
import {
  Anchor,
  Archive,
  Binary,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Copy,
  Cpu,
  Download,
  Eye,
  FileCode2,
  FileText,
  FolderOpen,
  GitBranch,
  Hammer,
  Lightbulb,
  List,
  Loader2,
  Maximize2,
  Minimize2,
  Network,
  RefreshCw,
  Search,
  ShieldAlert,
  Target,
  X,
  XCircle,
} from "lucide-react";
import { fetchDeliverableText, getDeliverableFileUrl, getDeliverablesZipUrl } from "@/lib/api";
import { computeCoverage, extractNodeText, formatBytes, formatDateTime } from "@/lib/format";
import { useI18n } from "@/lib/i18n";
import type {
  AnalysisAnchor,
  AnalysisNode,
  BuildArtifact,
  CoverageStats,
  DeliverableFile,
  GraphOverview,
  Sample,
  SymbolItem,
  TaskDeliverablesResponse,
} from "@/lib/types";
import { IntentGraphView } from "./intent-graph-view";
import { Markdown } from "./markdown";
import { StatusBadge } from "./status-badge";

type LeftTab = "graph" | "symbols" | "artifacts" | "deliverables";
type DeliverableScope = "deliverables" | "shared" | "unpacked";

interface LeftPaneProps {
  taskId?: number | string;
  graph: GraphOverview | null;
  symbols: SymbolItem[];
  symbolsTotal: number;
  symbolsCoverage: CoverageStats | null;
  symbolKind: string;
  symbolQuery: string;
  onSymbolKindChange: (kind: string) => void;
  onSymbolQueryChange: (q: string) => void;
  artifacts: BuildArtifact[];
  deliverables?: TaskDeliverablesResponse | null;
  onRefreshDeliverables?: () => void | Promise<void>;
  isMaximized?: boolean;
  onToggleMaximize?: () => void;
}

const SYMBOL_KINDS = ["", "function", "section", "string", "import", "export", "const", "struct", "module", "sample"];

export function LeftPane({
  taskId,
  graph,
  symbols,
  symbolsTotal,
  symbolsCoverage,
  symbolKind,
  symbolQuery,
  onSymbolKindChange,
  onSymbolQueryChange,
  artifacts,
  deliverables,
  onRefreshDeliverables,
  isMaximized,
  onToggleMaximize,
}: LeftPaneProps) {
  const { t } = useI18n();
  const [activeTab, setActiveTab] = useState<LeftTab>("graph");
  const [graphView, setGraphView] = useState<"visual" | "list">("visual");
  const [selectedNodeId, setSelectedNodeId] = useState<number | null>(null);
  const [expandedArtifacts, setExpandedArtifacts] = useState<Record<number, boolean>>({});

  // Deliverables state
  const [delivScope, setDelivScope] = useState<DeliverableScope>("deliverables");
  const [previewFile, setPreviewFile] = useState<{ file: DeliverableFile; scope: DeliverableScope } | null>(null);
  const [previewText, setPreviewText] = useState<string>("");
  const [previewLoading, setPreviewLoading] = useState(false);
  const [previewError, setPreviewError] = useState<string | null>(null);
  const [copiedPreview, setCopiedPreview] = useState(false);

  const effectiveTaskId = taskId ?? graph?.task?.id ?? 0;
  const deliverableItems = deliverables?.deliverables ?? [];
  const sharedItems = deliverables?.shared ?? [];
  const unpackedItems = deliverables?.unpacked ?? [];
  const totalDeliverablesCount = deliverableItems.length;

  const activeScopeFiles: DeliverableFile[] =
    delivScope === "shared" ? sharedItems : delivScope === "unpacked" ? unpackedItems : deliverableItems;

  const handleOpenPreview = async (file: DeliverableFile, scope: DeliverableScope) => {
    if (!effectiveTaskId) return;
    if (previewFile?.file.path === file.path && previewFile?.scope === scope) {
      setPreviewFile(null);
      return;
    }
    setPreviewFile({ file, scope });
    setPreviewText("");
    setPreviewError(null);
    setPreviewLoading(true);
    try {
      const text = await fetchDeliverableText(effectiveTaskId, file.path, scope);
      setPreviewText(text);
    } catch (err) {
      setPreviewError(err instanceof Error ? err.message : "Failed to load file preview");
    } finally {
      setPreviewLoading(false);
    }
  };

  const handleCopyPreview = async () => {
    if (!previewText) return;
    try {
      await navigator.clipboard.writeText(previewText);
      setCopiedPreview(true);
      window.setTimeout(() => setCopiedPreview(false), 1500);
    } catch {
      // ignore
    }
  };

  const goals = useMemo(() => graph?.goals ?? [], [graph]);
  const runningIntents = useMemo(() => graph?.running_intents ?? [], [graph]);
  const openIntents = useMemo(() => graph?.open_intents ?? [], [graph]);
  const doneIntents = useMemo(() => graph?.recent_done_intents ?? [], [graph]);
  const facts = useMemo(() => graph?.recent_facts ?? [], [graph]);
  const conclusions = useMemo(() => graph?.conclusions ?? [], [graph]);
  const hints = useMemo(() => graph?.hints ?? [], [graph]);
  const edges = useMemo(() => graph?.edges ?? [], [graph]);
  const anchors = useMemo(() => graph?.anchors ?? [], [graph]);
  const samples = useMemo(() => graph?.samples ?? [], [graph]);
  const constraints = useMemo(() => graph?.constraints ?? [], [graph]);

  const symbolMap = useMemo(() => {
    const map = new Map<number, SymbolItem>();
    for (const s of symbols) {
      map.set(s.id, s);
    }
    return map;
  }, [symbols]);

  const anchorsByNode = useMemo(() => {
    const map = new Map<number, AnalysisAnchor[]>();
    for (const a of anchors) {
      const list = map.get(a.node_id) ?? [];
      list.push(a);
      map.set(a.node_id, list);
    }
    return map;
  }, [anchors]);

  const nodeLabelMap = useMemo(() => {
    const map = new Map<number, string>();
    const all = [...goals, ...runningIntents, ...openIntents, ...doneIntents, ...facts, ...conclusions, ...hints];
    for (const n of all) {
      const extracted = extractNodeText(n.payload);
      map.set(n.id, `#${n.id} (${n.kind}) ${extracted.title.slice(0, 48)}`);
    }
    return map;
  }, [goals, runningIntents, openIntents, doneIntents, facts, conclusions, hints]);

  const cov = computeCoverage(symbolsCoverage ?? graph?.coverage);

  const toggleArtifact = (id: number) => {
    setExpandedArtifacts((prev) => ({ ...prev, [id]: !prev[id] }));
  };

  return (
    <div className="flex h-full min-w-0 flex-col overflow-hidden bg-background">
      {/* Pane Tab Header */}
      <div className="flex shrink-0 items-center justify-between border-b border-border bg-muted/40 px-2 pt-2 gap-1">
        <div className="flex min-w-0 items-center gap-1 overflow-x-auto">
          <button
            type="button"
            onClick={() => setActiveTab("graph")}
            className={`flex shrink-0 items-center gap-1.5 rounded-t-md border-b-2 px-2.5 py-2 font-mono text-xs transition-colors cursor-pointer ${
              activeTab === "graph"
                ? "border-primary bg-background text-foreground font-semibold"
                : "border-transparent text-muted-foreground hover:text-foreground"
            }`}
          >
            <GitBranch className="h-3.5 w-3.5" />
            {t("wb.left.tabGraph")}
          </button>

          <button
            type="button"
            onClick={() => setActiveTab("symbols")}
            className={`flex shrink-0 items-center gap-1.5 rounded-t-md border-b-2 px-2.5 py-2 font-mono text-xs transition-colors cursor-pointer ${
              activeTab === "symbols"
                ? "border-primary bg-background text-foreground font-semibold"
                : "border-transparent text-muted-foreground hover:text-foreground"
            }`}
          >
            <Binary className="h-3.5 w-3.5" />
            {t("wb.left.tabSymbols")} ({symbolsTotal || symbols.length})
          </button>

          <button
            type="button"
            onClick={() => setActiveTab("artifacts")}
            className={`flex shrink-0 items-center gap-1.5 rounded-t-md border-b-2 px-2.5 py-2 font-mono text-xs transition-colors cursor-pointer ${
              activeTab === "artifacts"
                ? "border-primary bg-background text-foreground font-semibold"
                : "border-transparent text-muted-foreground hover:text-foreground"
            }`}
          >
            <Hammer className="h-3.5 w-3.5" />
            {t("wb.left.tabArtifacts")} ({artifacts.length})
          </button>

          <button
            type="button"
            onClick={() => setActiveTab("deliverables")}
            className={`flex shrink-0 items-center gap-1.5 rounded-t-md border-b-2 px-2.5 py-2 font-mono text-xs transition-colors cursor-pointer ${
              activeTab === "deliverables"
                ? "border-primary bg-background text-foreground font-semibold"
                : "border-transparent text-muted-foreground hover:text-foreground"
            }`}
          >
            <FolderOpen className="h-3.5 w-3.5" />
            {t("wb.left.tabDeliverables")} ({totalDeliverablesCount})
          </button>
        </div>

        {onToggleMaximize && (
          <button
            type="button"
            onClick={onToggleMaximize}
            title={isMaximized ? t("wb.focusRestore") : t("wb.focusMaximize")}
            className="mb-1 inline-flex h-6 w-6 shrink-0 items-center justify-center rounded border border-border bg-background text-muted-foreground hover:bg-accent hover:text-foreground transition-colors cursor-pointer"
          >
            {isMaximized ? <Minimize2 className="h-3.5 w-3.5" /> : <Maximize2 className="h-3.5 w-3.5" />}
          </button>
        )}
      </div>

      {/* Tab Body */}
      <div className="flex-1 overflow-y-auto p-3 space-y-4">
        {activeTab === "graph" && (
          <>
            {/* Visual Graph / List View Switcher */}
            <div className="flex items-center justify-between gap-2">
              <div className="inline-flex rounded-md border border-border bg-muted/40 p-0.5 font-mono text-[11px]">
                <button
                  type="button"
                  onClick={() => setGraphView("visual")}
                  className={`inline-flex items-center gap-1 rounded px-2.5 py-1 transition-colors cursor-pointer ${
                    graphView === "visual"
                      ? "bg-background text-foreground font-semibold shadow-2xs"
                      : "text-muted-foreground hover:text-foreground"
                  }`}
                >
                  <Network className="h-3 w-3 text-teal-600 dark:text-teal-400" />
                  {t("wb.left.viewVisual")}
                </button>
                <button
                  type="button"
                  onClick={() => setGraphView("list")}
                  className={`inline-flex items-center gap-1 rounded px-2.5 py-1 transition-colors cursor-pointer ${
                    graphView === "list"
                      ? "bg-background text-foreground font-semibold shadow-2xs"
                      : "text-muted-foreground hover:text-foreground"
                  }`}
                >
                  <List className="h-3 w-3" />
                  {t("wb.left.viewList")}
                </button>
              </div>
              <span className="font-mono text-[10px] text-muted-foreground">
                {goals.length}G · {runningIntents.length + openIntents.length + doneIntents.length}I · {facts.length}F · {conclusions.length}C
              </span>
            </div>

            {graphView === "visual" ? (
              <>
                {constraints.length > 0 && (
                  <div className="rounded-md border border-border bg-card p-2.5">
                    <div className="mb-1.5 flex items-center gap-1.5 font-mono text-[11px] uppercase tracking-wider text-muted-foreground">
                      <ShieldAlert className="h-3.5 w-3.5 text-amber-500" />
                      {t("wb.left.constraints")} ({constraints.length})
                    </div>
                    <div className="space-y-1">
                      {constraints.map((c) => (
                        <div key={c.id} className="flex items-start gap-2 text-xs">
                          <StatusBadge status={c.kind} className="shrink-0" />
                          <span className="text-foreground">{c.text}</span>
                        </div>
                      ))}
                    </div>
                  </div>
                )}
                <IntentGraphView
                  graph={graph}
                  symbols={symbols}
                  selectedNodeId={selectedNodeId}
                  onSelectNode={setSelectedNodeId}
                />
              </>
            ) : (
              <>
                {/* Constraints */}
                {constraints.length > 0 && (
                  <div className="rounded-md border border-border bg-card p-2.5">
                    <div className="mb-1.5 flex items-center gap-1.5 font-mono text-[11px] uppercase tracking-wider text-muted-foreground">
                      <ShieldAlert className="h-3.5 w-3.5 text-amber-500" />
                      {t("wb.left.constraints")} ({constraints.length})
                    </div>
                    <div className="space-y-1">
                      {constraints.map((c) => (
                        <div key={c.id} className="flex items-start gap-2 text-xs">
                          <StatusBadge status={c.kind} className="shrink-0" />
                          <span className="text-foreground">{c.text}</span>
                        </div>
                      ))}
                    </div>
                  </div>
                )}

            {/* Goals */}
            <GraphSection
              title={t("wb.left.goals")}
              icon={<Target className="h-3.5 w-3.5 text-sky-500" />}
              nodes={goals}
              emptyText={t("wb.left.emptyGoals")}
              anchorsByNode={anchorsByNode}
              symbolMap={symbolMap}
              selectedNodeId={selectedNodeId}
              onSelectNode={(id) => setSelectedNodeId((cur) => (cur === id ? null : id))}
            />

            {/* Intents */}
            <GraphSection
              title={t("wb.left.intents")}
              icon={<Cpu className="h-3.5 w-3.5 text-indigo-500" />}
              nodes={[...runningIntents, ...openIntents, ...doneIntents]}
              emptyText={t("wb.left.emptyIntents")}
              anchorsByNode={anchorsByNode}
              symbolMap={symbolMap}
              selectedNodeId={selectedNodeId}
              onSelectNode={(id) => setSelectedNodeId((cur) => (cur === id ? null : id))}
              showPriority
            />

            {/* Facts */}
            <GraphSection
              title={t("wb.left.facts")}
              icon={<CheckCircle2 className="h-3.5 w-3.5 text-emerald-500" />}
              nodes={facts}
              emptyText={t("wb.left.emptyFacts")}
              anchorsByNode={anchorsByNode}
              symbolMap={symbolMap}
              selectedNodeId={selectedNodeId}
              onSelectNode={(id) => setSelectedNodeId((cur) => (cur === id ? null : id))}
            />

            {/* Conclusions */}
            <GraphSection
              title={t("wb.left.conclusions")}
              icon={<FileCode2 className="h-3.5 w-3.5 text-violet-500" />}
              nodes={conclusions}
              emptyText={t("wb.left.emptyConclusions")}
              anchorsByNode={anchorsByNode}
              symbolMap={symbolMap}
              selectedNodeId={selectedNodeId}
              onSelectNode={(id) => setSelectedNodeId((cur) => (cur === id ? null : id))}
            />

            {/* Hints */}
            {hints.length > 0 && (
              <GraphSection
                title={t("wb.left.hints")}
                icon={<Lightbulb className="h-3.5 w-3.5 text-amber-500" />}
                nodes={hints}
                emptyText={t("wb.left.emptyHints")}
                anchorsByNode={anchorsByNode}
                symbolMap={symbolMap}
                selectedNodeId={selectedNodeId}
                onSelectNode={(id) => setSelectedNodeId((cur) => (cur === id ? null : id))}
              />
            )}

            {/* Edges Lineage */}
            <div className="rounded-md border border-border bg-card p-3">
              <div className="mb-2 flex items-center justify-between">
                <div className="flex items-center gap-1.5 font-mono text-xs font-semibold uppercase tracking-wider text-muted-foreground">
                  <GitBranch className="h-3.5 w-3.5 text-sky-500" />
                  {t("wb.left.lineageEdges")} ({edges.length})
                </div>
                {selectedNodeId !== null && (
                  <button
                    type="button"
                    onClick={() => setSelectedNodeId(null)}
                    className="font-mono text-[11px] text-sky-600 dark:text-sky-400 hover:underline cursor-pointer"
                  >
                    {t("wb.left.clearFilter")} (#{selectedNodeId})
                  </button>
                )}
              </div>

              {edges.length === 0 ? (
                <p className="font-mono text-xs text-muted-foreground">{t("wb.left.emptyEdges")}</p>
              ) : (
                <div className="space-y-1.5 max-h-60 overflow-y-auto pr-1">
                  {edges
                    .filter(
                      (edge) =>
                        selectedNodeId === null || edge.src_id === selectedNodeId || edge.dst_id === selectedNodeId,
                    )
                    .map((edge, idx) => (
                      <div
                        key={`${edge.src_id}-${edge.rel}-${edge.dst_id}-${idx}`}
                        className="flex flex-wrap items-center gap-1.5 rounded border border-border bg-muted/40 px-2 py-1.5 font-mono text-[11px]"
                      >
                        <button
                          type="button"
                          onClick={() => setSelectedNodeId(edge.src_id)}
                          className="rounded bg-background border border-border px-1.5 py-0.5 text-foreground hover:text-sky-600 dark:hover:text-sky-400 cursor-pointer"
                          title={nodeLabelMap.get(edge.src_id) ?? `Node #${edge.src_id}`}
                        >
                          #{edge.src_id}
                        </button>
                        <span className="rounded border border-sky-500/30 bg-sky-500/10 px-1.5 py-0.5 text-[10px] uppercase text-sky-700 dark:text-sky-300">
                          {edge.rel}
                        </span>
                        <span className="text-muted-foreground">-&gt;</span>
                        <button
                          type="button"
                          onClick={() => setSelectedNodeId(edge.dst_id)}
                          className="rounded bg-background border border-border px-1.5 py-0.5 text-foreground hover:text-sky-600 dark:hover:text-sky-400 cursor-pointer"
                          title={nodeLabelMap.get(edge.dst_id) ?? `Node #${edge.dst_id}`}
                        >
                          #{edge.dst_id}
                        </button>
                        {nodeLabelMap.get(edge.dst_id) && (
                          <span className="truncate text-muted-foreground max-w-[180px]">
                            {nodeLabelMap.get(edge.dst_id)}
                          </span>
                        )}
                      </div>
                    ))}
                </div>
              )}
            </div>
              </>
            )}
          </>
        )}

        {activeTab === "symbols" && (
          <>
            {/* Samples Metadata */}
            <div className="space-y-2">
              <div className="font-mono text-xs font-semibold uppercase tracking-wider text-muted-foreground">
                {t("wb.left.samples")} ({samples.length})
              </div>
              {samples.length === 0 ? (
                <div className="rounded-md border border-border bg-card p-3 font-mono text-xs text-muted-foreground">
                  {t("wb.left.emptySamples")}
                </div>
              ) : (
                samples.map((s: Sample) => (
                  <div key={s.id} className="rounded-md border border-border bg-card p-3 space-y-2">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-mono text-xs font-semibold truncate">{s.name}</span>
                      <div className="flex items-center gap-1.5 shrink-0">
                        <span className="rounded border border-border bg-muted px-1.5 py-0.5 font-mono text-[10px] text-sky-700 dark:text-sky-300">
                          {s.format} {s.arch} ({s.bits}b)
                        </span>
                        <span
                          className={`rounded border px-1.5 py-0.5 font-mono text-[10px] ${
                            s.stripped
                              ? "border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300"
                              : "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
                          }`}
                        >
                          {s.stripped ? t("wb.left.stripped") : t("wb.left.hasSymbols")}
                        </span>
                      </div>
                    </div>
                    <div className="grid grid-cols-2 gap-x-3 gap-y-1 font-mono text-[11px] text-muted-foreground">
                      <div className="col-span-2 truncate">
                        <span>sha256: </span>
                        <span className="text-foreground">{s.sha256}</span>
                      </div>
                      <div>
                        <span>entry: </span>
                        <span className="text-foreground">{s.entry_va || "-"}</span>
                      </div>
                      <div>
                        <span>size: </span>
                        <span className="text-foreground">{formatBytes(s.size_bytes)}</span>
                      </div>
                    </div>
                  </div>
                ))
              )}
            </div>

            {/* Coverage Progress */}
            <div className="rounded-md border border-border bg-card p-3">
              <div className="mb-1.5 flex items-center justify-between font-mono text-xs">
                <span className="text-muted-foreground">{t("wb.left.funcCoverage")}</span>
                <span className="text-sky-600 dark:text-sky-400 font-semibold">
                  {cov.analyzed}/{cov.total} ({cov.percent}%)
                </span>
              </div>
              <div className="h-2 w-full overflow-hidden rounded-full bg-muted border border-border">
                <div
                  className="h-full bg-gradient-to-r from-sky-500 to-emerald-500 transition-all duration-300"
                  style={{ width: `${cov.percent}%` }}
                />
              </div>
            </div>

            {/* Symbol Search & Filter */}
            <div className="flex flex-wrap gap-2">
              <div className="relative flex-1 min-w-[160px]">
                <Search className="pointer-events-none absolute left-2.5 top-2.5 h-3.5 w-3.5 text-muted-foreground" />
                <input
                  type="text"
                  value={symbolQuery}
                  onChange={(e) => onSymbolQueryChange(e.target.value)}
                  placeholder={t("wb.left.filterSymbols")}
                  className="w-full rounded-md border border-input bg-background pl-8 pr-3 py-1.5 font-mono text-xs text-foreground placeholder:text-muted-foreground focus:border-ring focus:outline-none"
                />
              </div>
              <select
                value={symbolKind}
                onChange={(e) => onSymbolKindChange(e.target.value)}
                className="rounded-md border border-input bg-background px-2.5 py-1.5 font-mono text-xs text-foreground focus:border-ring focus:outline-none"
              >
                {SYMBOL_KINDS.map((k) => (
                  <option key={k || "all"} value={k}>
                    {k ? `${k}` : t("wb.left.allKinds")}
                  </option>
                ))}
              </select>
            </div>

            {/* Symbol Table */}
            <div className="overflow-x-auto rounded-md border border-border bg-card">
              <table className="w-full text-left border-collapse font-mono text-xs">
                <thead>
                  <tr className="border-b border-border bg-muted/40 text-[10px] uppercase tracking-wider text-muted-foreground">
                    <th className="px-2.5 py-2">{t("wb.left.symName")}</th>
                    <th className="px-2.5 py-2">{t("wb.left.symKind")}</th>
                    <th className="px-2.5 py-2">{t("wb.left.symVa")}</th>
                    <th className="px-2.5 py-2 text-right">{t("wb.left.symSize")}</th>
                    <th className="px-2.5 py-2 text-center">{t("wb.left.symState")}</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-border">
                  {symbols.length === 0 ? (
                    <tr>
                      <td colSpan={5} className="px-3 py-8 text-center text-muted-foreground">
                        {t("wb.left.symEmpty")}
                      </td>
                    </tr>
                  ) : (
                    symbols.map((sym) => {
                      const symSize = sym.size_bytes ?? sym.size ?? 0;
                      return (
                        <tr key={sym.id} className="hover:bg-muted/30">
                          <td className="px-2.5 py-2 max-w-[150px]">
                            <div className="truncate text-foreground" title={sym.name}>
                              {sym.name}
                            </div>
                            {sym.signature && (
                              <div className="truncate text-[10px] text-muted-foreground" title={sym.signature}>
                                {sym.signature}
                              </div>
                            )}
                          </td>
                          <td className="px-2.5 py-2 text-muted-foreground">{sym.kind}</td>
                          <td className="px-2.5 py-2 text-sky-600 dark:text-sky-400">{sym.va_start || "-"}</td>
                          <td className="px-2.5 py-2 text-right text-muted-foreground">{symSize}</td>
                          <td className="px-2.5 py-2 text-center">
                            {sym.analyzed ? (
                              <span className="inline-flex items-center gap-1 rounded border border-emerald-500/40 bg-emerald-500/10 px-1.5 py-0.5 text-[10px] text-emerald-700 dark:text-emerald-300">
                                {t("wb.left.symAnalyzed")}
                              </span>
                            ) : (
                              <span className="inline-flex items-center rounded border border-border bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground">
                                {t("wb.left.symRaw")}
                              </span>
                            )}
                          </td>
                        </tr>
                      );
                    })
                  )}
                </tbody>
              </table>
            </div>
          </>
        )}

        {activeTab === "artifacts" && (
          <div className="space-y-3">
            {artifacts.length === 0 ? (
              <div className="rounded-md border border-border bg-card p-6 text-center font-mono text-xs text-muted-foreground">
                {t("wb.left.artifactsEmpty")}
              </div>
            ) : (
              artifacts.map((art) => {
                const isFullMatch = art.match_total > 0 && art.match_passed === art.match_total;
                const expanded = Boolean(expandedArtifacts[art.id]);
                return (
                  <div key={art.id} className="rounded-md border border-border bg-card p-3 space-y-2">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex items-center gap-2 font-mono text-xs">
                        <span className="rounded border border-border bg-muted px-1.5 py-0.5 uppercase text-sky-700 dark:text-sky-300">
                          {art.lang}
                        </span>
                        <span className="font-semibold">
                          {t("wb.left.artifact")} #{art.id}
                        </span>
                        {art.intent_id ? <span className="text-muted-foreground">intent #{art.intent_id}</span> : null}
                      </div>

                      <div className="flex items-center gap-1.5 font-mono text-[11px]">
                        {art.compile_ok ? (
                          <span className="inline-flex items-center gap-1 rounded border border-emerald-500/40 bg-emerald-500/10 px-2 py-0.5 text-emerald-700 dark:text-emerald-300">
                            <CheckCircle2 className="h-3 w-3" />
                            {t("wb.left.compiled")} (rc={art.exit_code})
                          </span>
                        ) : (
                          <span className="inline-flex items-center gap-1 rounded border border-rose-500/40 bg-rose-500/10 px-2 py-0.5 text-rose-700 dark:text-rose-300">
                            <XCircle className="h-3 w-3" />
                            {t("wb.left.buildFail")} (rc={art.exit_code})
                          </span>
                        )}

                        {art.match_total > 0 && (
                          <span
                            className={`rounded border px-2 py-0.5 font-semibold ${
                              isFullMatch
                                ? "border-emerald-500/50 bg-emerald-500/15 text-emerald-700 dark:text-emerald-300"
                                : "border-amber-500/50 bg-amber-500/15 text-amber-700 dark:text-amber-300"
                            }`}
                          >
                            {art.match_passed}/{art.match_total} {isFullMatch ? t("wb.left.match") : t("wb.left.mismatch")}
                          </span>
                        )}
                      </div>
                    </div>

                    <div className="space-y-1 font-mono text-[11px] text-muted-foreground">
                      <div className="truncate" title={art.source_path}>
                        <span>src: </span>
                        <span className="text-foreground">{art.source_path}</span>
                      </div>
                      {art.binary_path && (
                        <div className="truncate" title={art.binary_path}>
                          <span>bin: </span>
                          <span className="text-foreground">{art.binary_path}</span>
                        </div>
                      )}
                      {art.compile_cmd && (
                        <div className="rounded bg-muted px-2 py-1 text-foreground break-all border border-border">
                          $ {art.compile_cmd}
                        </div>
                      )}
                    </div>

                    {art.diff_summary && (
                      <div className="rounded border border-border bg-muted/40 p-2 font-mono text-[11px] text-foreground whitespace-pre-wrap">
                        {art.diff_summary}
                      </div>
                    )}

                    {(art.stdout_preview || art.stderr_preview) && (
                      <div>
                        <button
                          type="button"
                          onClick={() => toggleArtifact(art.id)}
                          className="inline-flex items-center gap-1 font-mono text-[11px] text-sky-600 dark:text-sky-400 hover:underline cursor-pointer"
                        >
                          {expanded ? <ChevronDown className="h-3 w-3" /> : <ChevronRight className="h-3 w-3" />}
                          {expanded ? t("wb.left.hidePreview") : t("wb.left.showPreview")}
                        </button>
                        {expanded && (
                          <div className="mt-2 space-y-2">
                            {art.stdout_preview && (
                              <pre className="max-h-40 overflow-auto rounded border border-border bg-muted/40 p-2 font-mono text-[11px] text-foreground">
                                {art.stdout_preview}
                              </pre>
                            )}
                            {art.stderr_preview && (
                              <pre className="max-h-40 overflow-auto rounded border border-rose-500/30 bg-rose-500/5 p-2 font-mono text-[11px] text-rose-700 dark:text-rose-300">
                                {art.stderr_preview}
                              </pre>
                            )}
                          </div>
                        )}
                      </div>
                    )}

                    <div className="font-mono text-[10px] text-muted-foreground">{formatDateTime(art.created_at)}</div>
                  </div>
                );
              })
            )}
          </div>
        )}

        {activeTab === "deliverables" && (
          <div className="space-y-3">
            {/* Top Action Bar */}
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-1 font-mono text-[11px]">
                <button
                  type="button"
                  onClick={() => {
                    setDelivScope("deliverables");
                    setPreviewFile(null);
                  }}
                  className={`rounded-md border px-2 py-1 transition-colors cursor-pointer ${
                    delivScope === "deliverables"
                      ? "border-primary bg-primary text-primary-foreground font-semibold"
                      : "border-border bg-card text-muted-foreground hover:text-foreground"
                  }`}
                >
                  deliverables/ ({deliverableItems.length})
                </button>
                {sharedItems.length > 0 && (
                  <button
                    type="button"
                    onClick={() => {
                      setDelivScope("shared");
                      setPreviewFile(null);
                    }}
                    className={`rounded-md border px-2 py-1 transition-colors cursor-pointer ${
                      delivScope === "shared"
                        ? "border-primary bg-primary text-primary-foreground font-semibold"
                        : "border-border bg-card text-muted-foreground hover:text-foreground"
                    }`}
                  >
                    shared/ ({sharedItems.length})
                  </button>
                )}
                {unpackedItems.length > 0 && (
                  <button
                    type="button"
                    onClick={() => {
                      setDelivScope("unpacked");
                      setPreviewFile(null);
                    }}
                    className={`rounded-md border px-2 py-1 transition-colors cursor-pointer ${
                      delivScope === "unpacked"
                        ? "border-primary bg-primary text-primary-foreground font-semibold"
                        : "border-border bg-card text-muted-foreground hover:text-foreground"
                    }`}
                  >
                    unpacked/ ({unpackedItems.length})
                  </button>
                )}
              </div>

              <div className="flex items-center gap-1.5">
                {onRefreshDeliverables && (
                  <button
                    type="button"
                    onClick={() => void onRefreshDeliverables()}
                    title={t("common.refresh")}
                    className="inline-flex h-7 w-7 items-center justify-center rounded-md border border-border bg-background text-muted-foreground hover:bg-accent hover:text-foreground cursor-pointer"
                  >
                    <RefreshCw className="h-3.5 w-3.5" />
                  </button>
                )}
                {effectiveTaskId && totalDeliverablesCount > 0 && (
                  <a
                    href={getDeliverablesZipUrl(effectiveTaskId)}
                    download
                    className="inline-flex items-center gap-1.5 rounded-md bg-primary px-2.5 py-1 font-mono text-[11px] font-semibold text-primary-foreground hover:opacity-90 transition-opacity"
                  >
                    <Archive className="h-3.5 w-3.5" />
                    {t("wb.left.downloadAllZip")}
                  </a>
                )}
              </div>
            </div>

            {/* File List */}
            {activeScopeFiles.length === 0 ? (
              <div className="rounded-md border border-dashed border-border bg-card p-6 text-center font-mono text-xs text-muted-foreground">
                {t("wb.left.deliverablesEmpty")}
              </div>
            ) : (
              <div className="space-y-1.5">
                {activeScopeFiles.map((file) => {
                  const isPreviewing = previewFile?.file.path === file.path && previewFile?.scope === delivScope;
                  return (
                    <div
                      key={`${delivScope}:${file.path}`}
                      className={`rounded-md border p-2.5 transition-colors ${
                        isPreviewing ? "border-teal-500/60 bg-teal-500/5" : "border-border bg-card"
                      }`}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <div className="flex min-w-0 flex-1 items-center gap-2">
                          <FileText className="h-3.5 w-3.5 shrink-0 text-teal-600 dark:text-teal-400" />
                          <div className="min-w-0">
                            <div className="truncate font-mono text-xs font-medium text-foreground" title={file.path}>
                              {file.name || file.path}
                            </div>
                            <div className="flex items-center gap-2 font-mono text-[10px] text-muted-foreground">
                              {file.path !== file.name && <span className="truncate max-w-[160px]">{file.path}</span>}
                              <span>{formatBytes(file.size)}</span>
                              {file.mod_time && <span>{formatDateTime(file.mod_time)}</span>}
                            </div>
                          </div>
                        </div>

                        <div className="flex shrink-0 items-center gap-1">
                          {file.previewable && !file.is_dir && (
                            <button
                              type="button"
                              onClick={() => void handleOpenPreview(file, delivScope)}
                              className={`inline-flex items-center gap-1 rounded border px-2 py-1 font-mono text-[10px] transition-colors cursor-pointer ${
                                isPreviewing
                                  ? "border-teal-500/50 bg-teal-500/15 text-teal-700 dark:text-teal-300"
                                  : "border-border bg-background text-muted-foreground hover:bg-accent hover:text-foreground"
                              }`}
                            >
                              <Eye className="h-3 w-3" />
                              {t("wb.left.preview")}
                            </button>
                          )}
                          {!file.is_dir && effectiveTaskId && (
                            <a
                              href={getDeliverableFileUrl(effectiveTaskId, file.path, delivScope, true)}
                              download={file.name}
                              className="inline-flex items-center gap-1 rounded border border-border bg-background px-2 py-1 font-mono text-[10px] text-foreground hover:bg-accent transition-colors"
                            >
                              <Download className="h-3 w-3" />
                              {t("wb.left.download")}
                            </a>
                          )}
                        </div>
                      </div>
                    </div>
                  );
                })}
              </div>
            )}

            {/* Inline Preview Viewer */}
            {previewFile && (
              <div className="rounded-lg border border-teal-500/40 bg-card shadow-xs overflow-hidden">
                <div className="flex items-center justify-between gap-2 border-b border-border bg-muted/40 px-3 py-2 font-mono text-[11px]">
                  <span className="truncate font-semibold text-foreground">{previewFile.file.path}</span>
                  <div className="flex shrink-0 items-center gap-1.5">
                    {previewText && (
                      <button
                        type="button"
                        onClick={() => void handleCopyPreview()}
                        className="inline-flex items-center gap-1 rounded border border-border bg-background px-2 py-0.5 text-[10px] hover:bg-accent cursor-pointer"
                      >
                        {copiedPreview ? <Check className="h-3 w-3 text-emerald-600" /> : <Copy className="h-3 w-3" />}
                        {copiedPreview ? t("report.copied") : "Copy"}
                      </button>
                    )}
                    <button
                      type="button"
                      onClick={() => setPreviewFile(null)}
                      className="inline-flex h-5 w-5 items-center justify-center rounded border border-border bg-background text-muted-foreground hover:bg-accent hover:text-foreground cursor-pointer"
                    >
                      <X className="h-3 w-3" />
                    </button>
                  </div>
                </div>
                <div className="max-h-80 overflow-auto p-3">
                  {previewLoading ? (
                    <div className="flex items-center gap-2 py-6 justify-center font-mono text-xs text-muted-foreground">
                      <Loader2 className="h-3.5 w-3.5 animate-spin text-primary" />
                      {t("common.loading")}
                    </div>
                  ) : previewError ? (
                    <div className="rounded border border-rose-500/40 bg-rose-500/10 p-2 font-mono text-xs text-rose-700 dark:text-rose-300">
                      {previewError}
                    </div>
                  ) : previewFile.file.name.toLowerCase().endsWith(".md") ? (
                    <Markdown text={previewText} compact />
                  ) : (
                    <pre className="font-mono text-[11px] leading-relaxed text-foreground whitespace-pre-wrap [overflow-wrap:anywhere]">
                      {previewText}
                    </pre>
                  )}
                </div>
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  );
}

function GraphSection({
  title,
  icon,
  nodes,
  emptyText,
  anchorsByNode,
  symbolMap,
  selectedNodeId,
  onSelectNode,
  showPriority = false,
}: {
  title: string;
  icon: React.ReactNode;
  nodes: AnalysisNode[];
  emptyText: string;
  anchorsByNode: Map<number, AnalysisAnchor[]>;
  symbolMap: Map<number, SymbolItem>;
  selectedNodeId: number | null;
  onSelectNode: (id: number) => void;
  showPriority?: boolean;
}) {
  return (
    <div className="space-y-2">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-1.5 font-mono text-xs font-semibold uppercase tracking-wider text-muted-foreground">
          {icon}
          {title} ({nodes.length})
        </div>
      </div>

      {nodes.length === 0 ? (
        <div className="rounded-md border border-border bg-muted/20 px-3 py-2 font-mono text-xs text-muted-foreground">
          {emptyText}
        </div>
      ) : (
        <div className="space-y-2">
          {nodes.map((node) => {
            const info = extractNodeText(node.payload);
            const nodeAnchors = anchorsByNode.get(node.id) ?? [];
            const isSelected = selectedNodeId === node.id;

            return (
              <div
                key={node.id}
                onClick={() => onSelectNode(node.id)}
                className={`rounded-md border p-2.5 transition-colors cursor-pointer ${
                  isSelected
                    ? "border-sky-500/70 bg-sky-500/10"
                    : "border-border bg-card hover:border-ring/60"
                }`}
              >
                <div className="flex flex-wrap items-center justify-between gap-1.5 mb-1">
                  <div className="flex items-center gap-1.5 font-mono text-[11px]">
                    <span className="text-muted-foreground">#{node.id}</span>
                    <StatusBadge status={node.state} />
                    {showPriority && (
                      <span className="rounded border border-border bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground">
                        P{node.priority}
                      </span>
                    )}
                    {node.owner && <span className="text-sky-600 dark:text-sky-400">{node.owner}</span>}
                  </div>
                  {info.confidence && (
                    <span className="rounded border border-emerald-500/30 bg-emerald-500/10 px-1.5 py-0.5 font-mono text-[10px] text-emerald-700 dark:text-emerald-300">
                      conf: {info.confidence}
                    </span>
                  )}
                </div>

                <div className="text-xs font-medium leading-snug">{info.title}</div>
                {info.body && <p className="mt-1 text-xs text-muted-foreground leading-relaxed">{info.body}</p>}
                {info.evidence && (
                  <div className="mt-1.5 rounded border border-border bg-muted/40 px-2 py-1 font-mono text-[11px] text-muted-foreground break-words">
                    evidence: {info.evidence}
                  </div>
                )}
                {node.blocked_reason && (
                  <div className="mt-1 font-mono text-[11px] text-amber-600 dark:text-amber-300">
                    blocked: {node.blocked_reason}
                  </div>
                )}

                {nodeAnchors.length > 0 && (
                  <div className="mt-2 flex flex-wrap gap-1">
                    {nodeAnchors.map((a) => {
                      const sym = symbolMap.get(a.symbol_id);
                      return (
                        <span
                          key={`${a.node_id}-${a.symbol_id}`}
                          className="inline-flex items-center gap-1 rounded border border-sky-500/30 bg-sky-500/10 px-1.5 py-0.5 font-mono text-[10px] text-sky-700 dark:text-sky-300"
                        >
                          <Anchor className="h-2.5 w-2.5" />
                          {sym ? `${sym.name}${sym.va_start ? ` @ ${sym.va_start}` : ""}` : `sym#${a.symbol_id}`}
                        </span>
                      );
                    })}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
