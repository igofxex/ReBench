"use client";

import React, { useMemo, useRef, useState } from "react";
import {
  Anchor,
  CheckCircle2,
  Cpu,
  FileCode2,
  RotateCcw,
  Target,
  X,
  ZoomIn,
  ZoomOut,
} from "lucide-react";
import { extractNodeText } from "@/lib/format";
import type { AnalysisAnchor, AnalysisEdge, AnalysisNode, GraphOverview, SymbolItem } from "@/lib/types";
import { StatusBadge } from "./status-badge";

interface IntentGraphViewProps {
  graph: GraphOverview | null;
  symbols?: SymbolItem[];
  selectedNodeId?: number | null;
  onSelectNode?: (id: number | null) => void;
}

type FilterMode = "all" | "running" | "open" | "done" | "issue";

interface LayoutNode {
  node: AnalysisNode;
  lane: 0 | 1 | 2 | 3;
  x: number;
  y: number;
  w: number;
  h: number;
  title: string;
  body: string;
  evidence: string;
  confidence: string;
}

const NODE_W = 216;
const NODE_H = 74;
const LANE_GAP_X = 96;
const NODE_GAP_Y = 22;
const PAD_X = 28;
const PAD_Y = 48;

const LANE_META = [
  { key: "goals", label: "Goals · 目标", accent: "#0284c7" },
  { key: "intents", label: "Intents · 子意图", accent: "#0d9488" },
  { key: "facts", label: "Facts · 已验证事实", accent: "#10b981" },
  { key: "conclusions", label: "Conclusions · 结论", accent: "#8b5cf6" },
] as const;

function classifyIntentState(state: string): "running" | "done" | "exhausted" | "blocked" | "open" {
  const s = (state || "").toLowerCase();
  if (s === "running" || s === "active") return "running";
  if (s === "done" || s === "met" || s === "confirmed" || s === "consumed") return "done";
  if (s === "exhausted") return "exhausted";
  if (s === "blocked" || s === "failed" || s === "abandoned" || s === "dismissed" || s === "deleted") return "blocked";
  return "open";
}

function getNodePalette(node: AnalysisNode): {
  stroke: string;
  fillClass: string;
  dot: string;
  badgeText: string;
  animated: boolean;
} {
  if (node.kind === "goal") {
    return {
      stroke: "#0284c7",
      fillClass: "fill-sky-50/95 dark:fill-sky-950/60",
      dot: "#0ea5e9",
      badgeText: "GOAL",
      animated: false,
    };
  }
  if (node.kind === "fact" || node.kind === "hint") {
    return {
      stroke: "#10b981",
      fillClass: "fill-emerald-50/90 dark:fill-emerald-950/55",
      dot: "#10b981",
      badgeText: node.kind === "hint" ? "HINT" : "FACT",
      animated: false,
    };
  }
  if (node.kind === "conclusion") {
    return {
      stroke: "#8b5cf6",
      fillClass: "fill-violet-50/95 dark:fill-violet-950/60",
      dot: "#8b5cf6",
      badgeText: "CONCLUSION",
      animated: false,
    };
  }

  // Intent states
  const cls = classifyIntentState(node.state);
  switch (cls) {
    case "running":
      return {
        stroke: "#0d9488",
        fillClass: "fill-teal-50/95 dark:fill-teal-950/65",
        dot: "#14b8a6",
        badgeText: "RUNNING",
        animated: true,
      };
    case "done":
      return {
        stroke: "#10b981",
        fillClass: "fill-emerald-50/90 dark:fill-emerald-950/55",
        dot: "#10b981",
        badgeText: "DONE",
        animated: false,
      };
    case "exhausted":
      return {
        stroke: "#d97706",
        fillClass: "fill-amber-50/95 dark:fill-amber-950/55",
        dot: "#f59e0b",
        badgeText: "EXHAUSTED",
        animated: false,
      };
    case "blocked":
      return {
        stroke: "#e11d48",
        fillClass: "fill-rose-50/95 dark:fill-rose-950/55",
        dot: "#f43f5e",
        badgeText: (node.state || "BLOCKED").toUpperCase(),
        animated: false,
      };
    default:
      return {
        stroke: "#64748b",
        fillClass: "fill-slate-50/95 dark:fill-slate-900/80",
        dot: "#94a3b8",
        badgeText: (node.state || "OPEN").toUpperCase(),
        animated: false,
      };
  }
}

export function IntentGraphView({
  graph,
  symbols = [],
  selectedNodeId: controlledSelectedId,
  onSelectNode,
}: IntentGraphViewProps) {
  const [internalSelectedId, setInternalSelectedId] = useState<number | null>(null);
  const selectedId = controlledSelectedId !== undefined ? controlledSelectedId : internalSelectedId;
  const setSelectedId = (id: number | null) => {
    setInternalSelectedId(id);
    onSelectNode?.(id);
  };

  const [filter, setFilter] = useState<FilterMode>("all");
  const [zoom, setZoom] = useState<number>(0.92);
  const [pan, setPan] = useState<{ x: number; y: number }>({ x: 0, y: 0 });
  const [dragging, setDragging] = useState(false);
  const dragStartRef = useRef<{ clientX: number; clientY: number; panX: number; panY: number } | null>(null);

  const symbolMap = useMemo(() => {
    const map = new Map<number, SymbolItem>();
    for (const s of symbols) map.set(s.id, s);
    return map;
  }, [symbols]);

  const anchorsByNode = useMemo(() => {
    const map = new Map<number, AnalysisAnchor[]>();
    for (const a of graph?.anchors ?? []) {
      const list = map.get(a.node_id) ?? [];
      list.push(a);
      map.set(a.node_id, list);
    }
    return map;
  }, [graph?.anchors]);

  // Deduplicate and organize into 4 lanes
  const { layoutNodes, nodeMap, visibleEdges, canvasWidth, canvasHeight, counts } = useMemo(() => {
    const goals = graph?.goals ?? [];
    const rawIntents = [
      ...(graph?.running_intents ?? []),
      ...(graph?.open_intents ?? []),
      ...(graph?.recent_done_intents ?? []),
    ];
    const intentMap = new Map<number, AnalysisNode>();
    for (const item of rawIntents) {
      if (!intentMap.has(item.id)) intentMap.set(item.id, item);
    }
    const stateOrder: Record<string, number> = { running: 0, open: 1, done: 2, exhausted: 3, blocked: 4 };
    const allIntents = Array.from(intentMap.values()).sort((a, b) => {
      const sa = stateOrder[classifyIntentState(a.state)] ?? 5;
      const sb = stateOrder[classifyIntentState(b.state)] ?? 5;
      if (sa !== sb) return sa - sb;
      return b.priority - a.priority || a.id - b.id;
    });

    const intentCounts = {
      all: allIntents.length,
      running: allIntents.filter((n) => classifyIntentState(n.state) === "running").length,
      open: allIntents.filter((n) => classifyIntentState(n.state) === "open").length,
      done: allIntents.filter((n) => classifyIntentState(n.state) === "done").length,
      issue: allIntents.filter((n) => {
        const c = classifyIntentState(n.state);
        return c === "exhausted" || c === "blocked";
      }).length,
    };

    const filteredIntents = allIntents.filter((n) => {
      if (filter === "all") return true;
      const cls = classifyIntentState(n.state);
      if (filter === "issue") return cls === "exhausted" || cls === "blocked";
      return cls === filter;
    });

    const facts = [...(graph?.recent_facts ?? []), ...(graph?.hints ?? [])];
    const conclusions = graph?.conclusions ?? [];

    const lanes: [AnalysisNode[], AnalysisNode[], AnalysisNode[], AnalysisNode[]] = [
      goals,
      filteredIntents,
      facts,
      conclusions,
    ];

    const placed: LayoutNode[] = [];
    const map = new Map<number, LayoutNode>();
    let maxRows = 1;

    lanes.forEach((laneNodes, laneIdx) => {
      if (laneNodes.length > maxRows) maxRows = laneNodes.length;
      const x = PAD_X + laneIdx * (NODE_W + LANE_GAP_X);
      laneNodes.forEach((node, rowIdx) => {
        const info = extractNodeText(node.payload);
        const ln: LayoutNode = {
          node,
          lane: laneIdx as 0 | 1 | 2 | 3,
          x,
          y: PAD_Y + rowIdx * (NODE_H + NODE_GAP_Y),
          w: NODE_W,
          h: NODE_H,
          title: info.title || `#${node.id}`,
          body: info.body || "",
          evidence: info.evidence || "",
          confidence: info.confidence || "",
        };
        placed.push(ln);
        map.set(node.id, ln);
      });
    });

    const edges: AnalysisEdge[] = (graph?.edges ?? []).filter(
      (e) => map.has(e.src_id) && map.has(e.dst_id) && e.src_id !== e.dst_id,
    );

    const w = PAD_X * 2 + 4 * NODE_W + 3 * LANE_GAP_X;
    const h = Math.max(320, PAD_Y + maxRows * (NODE_H + NODE_GAP_Y) + 32);

    return {
      layoutNodes: placed,
      nodeMap: map,
      visibleEdges: edges,
      canvasWidth: w,
      canvasHeight: h,
      counts: intentCounts,
    };
  }, [graph, filter]);

  // Connected lineage set when a node is selected
  const { connectedNodeIds, connectedEdgeKeys } = useMemo(() => {
    const nodes = new Set<number>();
    const edgeKeys = new Set<string>();
    if (selectedId === null) {
      return { connectedNodeIds: nodes, connectedEdgeKeys: edgeKeys };
    }
    nodes.add(selectedId);
    // BFS upstream & downstream along visible edges
    const queue = [selectedId];
    while (queue.length > 0) {
      const cur = queue.shift()!;
      visibleEdges.forEach((e, idx) => {
        const key = `${e.src_id}-${e.rel}-${e.dst_id}-${idx}`;
        if (e.src_id === cur || e.dst_id === cur) {
          edgeKeys.add(key);
          const other = e.src_id === cur ? e.dst_id : e.src_id;
          if (!nodes.has(other)) {
            nodes.add(other);
            queue.push(other);
          }
        }
      });
    }
    return { connectedNodeIds: nodes, connectedEdgeKeys: edgeKeys };
  }, [selectedId, visibleEdges]);

  const selectedLayoutNode = selectedId !== null ? nodeMap.get(selectedId) ?? null : null;

  const handlePointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    if ((e.target as HTMLElement).closest("[data-graph-node]")) return;
    setDragging(true);
    dragStartRef.current = {
      clientX: e.clientX,
      clientY: e.clientY,
      panX: pan.x,
      panY: pan.y,
    };
    e.currentTarget.setPointerCapture(e.pointerId);
  };

  const handlePointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!dragging || !dragStartRef.current) return;
    const dx = e.clientX - dragStartRef.current.clientX;
    const dy = e.clientY - dragStartRef.current.clientY;
    setPan({
      x: dragStartRef.current.panX + dx,
      y: dragStartRef.current.panY + dy,
    });
  };

  const handlePointerUp = () => {
    setDragging(false);
    dragStartRef.current = null;
  };

  const resetView = () => {
    setZoom(0.92);
    setPan({ x: 0, y: 0 });
  };

  if (layoutNodes.length === 0) {
    return (
      <div className="flex flex-col items-center justify-center rounded-lg border border-dashed border-border bg-muted/20 px-4 py-10 text-center font-mono text-xs text-muted-foreground">
        <Cpu className="mb-2 h-6 w-6 text-muted-foreground/50" />
        <p>暂无意向图谱节点，启动任务后将实时渲染 Goals → Intents → Facts → Conclusions 脉络。</p>
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-2.5">
      {/* Filter & Zoom Toolbar */}
      <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-border bg-card px-2.5 py-2">
        <div className="flex flex-wrap items-center gap-1 font-mono text-[10px]">
          {(
            [
              { id: "all", label: `全部 (${counts.all})` },
              { id: "running", label: `运行中 (${counts.running})`, dot: "bg-teal-500" },
              { id: "open", label: `待处理 (${counts.open})`, dot: "bg-slate-400" },
              { id: "done", label: `已完成 (${counts.done})`, dot: "bg-emerald-500" },
              { id: "issue", label: `阻塞/耗尽 (${counts.issue})`, dot: "bg-amber-500" },
            ] as const
          ).map((pill) => (
            <button
              key={pill.id}
              type="button"
              onClick={() => setFilter(pill.id)}
              className={`inline-flex items-center gap-1 rounded-full border px-2 py-0.5 transition-colors cursor-pointer ${
                filter === pill.id
                  ? "border-primary bg-primary text-primary-foreground font-semibold"
                  : "border-border bg-background text-muted-foreground hover:text-foreground"
              }`}
            >
              {"dot" in pill && <span className={`h-1.5 w-1.5 rounded-full ${pill.dot}`} />}
              {pill.label}
            </button>
          ))}
        </div>

        <div className="flex items-center gap-1 font-mono text-[10px]">
          <button
            type="button"
            onClick={() => setZoom((z) => Math.max(0.45, Number((z - 0.12).toFixed(2))))}
            title="缩小"
            className="inline-flex h-6 w-6 items-center justify-center rounded border border-border bg-background text-muted-foreground hover:bg-accent hover:text-foreground cursor-pointer"
          >
            <ZoomOut className="h-3 w-3" />
          </button>
          <span className="min-w-[38px] text-center text-muted-foreground">{Math.round(zoom * 100)}%</span>
          <button
            type="button"
            onClick={() => setZoom((z) => Math.min(1.6, Number((z + 0.12).toFixed(2))))}
            title="放大"
            className="inline-flex h-6 w-6 items-center justify-center rounded border border-border bg-background text-muted-foreground hover:bg-accent hover:text-foreground cursor-pointer"
          >
            <ZoomIn className="h-3 w-3" />
          </button>
          <button
            type="button"
            onClick={resetView}
            title="重置视图"
            className="inline-flex h-6 w-6 items-center justify-center rounded border border-border bg-background text-muted-foreground hover:bg-accent hover:text-foreground cursor-pointer"
          >
            <RotateCcw className="h-3 w-3" />
          </button>
        </div>
      </div>

      {/* Interactive SVG Canvas */}
      <div
        onPointerDown={handlePointerDown}
        onPointerMove={handlePointerMove}
        onPointerUp={handlePointerUp}
        onPointerCancel={handlePointerUp}
        className={`relative h-[380px] w-full overflow-hidden rounded-lg border border-border bg-muted/20 select-none ${
          dragging ? "cursor-grabbing" : "cursor-grab"
        }`}
      >
        {/* Subtle dot grid */}
        <div
          className="pointer-events-none absolute inset-0 opacity-35"
          style={{
            backgroundImage: "radial-gradient(circle, currentColor 1px, transparent 1px)",
            backgroundSize: "18px 18px",
          }}
        />

        <svg
          width="100%"
          height="100%"
          className="block h-full w-full"
          onClick={(e) => {
            if (e.target === e.currentTarget) setSelectedId(null);
          }}
        >
          <defs>
            <marker
              id="ig-arrow-default"
              viewBox="0 0 10 10"
              refX="8"
              refY="5"
              markerWidth="6"
              markerHeight="6"
              orient="auto-start-reverse"
            >
              <path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="#94a3b8" />
            </marker>
            <marker
              id="ig-arrow-active"
              viewBox="0 0 10 10"
              refX="8"
              refY="5"
              markerWidth="6.5"
              markerHeight="6.5"
              orient="auto-start-reverse"
            >
              <path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="#0d9488" />
            </marker>
          </defs>

          <g transform={`translate(${pan.x}, ${pan.y}) scale(${zoom})`}>
            {/* Lane Backgrounds & Headers */}
            {LANE_META.map((lane, idx) => {
              const lx = PAD_X + idx * (NODE_W + LANE_GAP_X) - 10;
              return (
                <g key={lane.key}>
                  <rect
                    x={lx}
                    y={10}
                    width={NODE_W + 20}
                    height={canvasHeight - 20}
                    rx={12}
                    className="fill-card/65 stroke-border/70"
                    strokeWidth={1}
                    strokeDasharray="4 4"
                  />
                  <circle cx={lx + 14} cy={27} r={4} fill={lane.accent} />
                  <text
                    x={lx + 24}
                    y={31}
                    className="fill-muted-foreground font-mono text-[11px] font-semibold"
                  >
                    {lane.label}
                  </text>
                </g>
              );
            })}

            {/* Curved Bezier Edges */}
            {visibleEdges.map((edge, idx) => {
              const src = nodeMap.get(edge.src_id);
              const dst = nodeMap.get(edge.dst_id);
              if (!src || !dst) return null;

              const key = `${edge.src_id}-${edge.rel}-${edge.dst_id}-${idx}`;
              const isHighlighted = selectedId !== null && connectedEdgeKeys.has(key);
              const isDimmed = selectedId !== null && !isHighlighted;

              const forward = dst.x >= src.x;
              const x1 = forward ? src.x + src.w : src.x;
              const y1 = src.y + src.h / 2;
              const x2 = forward ? dst.x : dst.x + dst.w;
              const y2 = dst.y + dst.h / 2;

              let pathD: string;
              let midX: number;
              let midY: number;

              if (src.lane === dst.lane) {
                // Same-lane arc to the right
                const bend = 34;
                const sx = src.x + src.w;
                const dx = dst.x + dst.w;
                pathD = `M ${sx} ${y1} C ${sx + bend} ${y1}, ${dx + bend} ${y2}, ${dx} ${y2}`;
                midX = sx + bend * 0.78;
                midY = (y1 + y2) / 2;
              } else {
                const dx = Math.max(40, Math.abs(x2 - x1) * 0.45);
                const c1x = forward ? x1 + dx : x1 - dx;
                const c2x = forward ? x2 - dx : x2 + dx;
                pathD = `M ${x1} ${y1} C ${c1x} ${y1}, ${c2x} ${y2}, ${x2} ${y2}`;
                midX = (x1 + x2) / 2;
                midY = (y1 + y2) / 2;
              }

              return (
                <g key={key} opacity={isDimmed ? 0.16 : 1} className="transition-opacity duration-200">
                  <path
                    d={pathD}
                    fill="none"
                    stroke={isHighlighted ? "#0d9488" : "#94a3b8"}
                    strokeWidth={isHighlighted ? 2.2 : 1.35}
                    markerEnd={isHighlighted ? "url(#ig-arrow-active)" : "url(#ig-arrow-default)"}
                  />
                  {edge.rel && (
                    <g transform={`translate(${midX}, ${midY})`}>
                      <rect
                        x={-28}
                        y={-9}
                        width={56}
                        height={16}
                        rx={8}
                        className="fill-background stroke-border"
                        strokeWidth={0.8}
                      />
                      <text
                        x={0}
                        y={2}
                        textAnchor="middle"
                        className={`font-mono text-[9px] ${
                          isHighlighted ? "fill-teal-600 dark:fill-teal-300 font-semibold" : "fill-muted-foreground"
                        }`}
                      >
                        {edge.rel.length > 10 ? `${edge.rel.slice(0, 9)}…` : edge.rel}
                      </text>
                    </g>
                  )}
                </g>
              );
            })}

            {/* Graph Nodes */}
            {layoutNodes.map((ln) => {
              const palette = getNodePalette(ln.node);
              const isSelected = selectedId === ln.node.id;
              const isConnected = selectedId === null || connectedNodeIds.has(ln.node.id);
              const titleText = ln.title.length > 26 ? `${ln.title.slice(0, 25)}…` : ln.title;
              const subText = ln.body ? (ln.body.length > 30 ? `${ln.body.slice(0, 29)}…` : ln.body) : ln.node.owner || "";

              return (
                <g
                  key={ln.node.id}
                  data-graph-node="1"
                  transform={`translate(${ln.x}, ${ln.y})`}
                  opacity={isConnected ? 1 : 0.24}
                  onClick={(e) => {
                    e.stopPropagation();
                    setSelectedId(isSelected ? null : ln.node.id);
                  }}
                  className="cursor-pointer transition-opacity duration-200"
                >
                  {palette.animated && (
                    <rect
                      x={-3}
                      y={-3}
                      width={ln.w + 6}
                      height={ln.h + 6}
                      rx={13}
                      fill="none"
                      stroke="#14b8a6"
                      strokeWidth={2}
                      opacity={0.45}
                      className="animate-pulse"
                    />
                  )}
                  <rect
                    x={0}
                    y={0}
                    width={ln.w}
                    height={ln.h}
                    rx={10}
                    className={palette.fillClass}
                    stroke={isSelected ? "#0ea5e9" : palette.stroke}
                    strokeWidth={isSelected ? 2.5 : 1.4}
                  />
                  {/* Left accent strip */}
                  <rect x={0} y={8} width={4} height={ln.h - 16} rx={2} fill={palette.stroke} />

                  {/* Top metadata row */}
                  <circle cx={15} cy={17} r={3.5} fill={palette.dot} className={palette.animated ? "animate-ping" : ""} />
                  <circle cx={15} cy={17} r={3.5} fill={palette.dot} />
                  <text x={24} y={20} className="fill-muted-foreground font-mono text-[10px] font-semibold">
                    #{ln.node.id} · {palette.badgeText}
                  </text>
                  {ln.node.kind === "intent" && (
                    <text
                      x={ln.w - 10}
                      y={20}
                      textAnchor="end"
                      className="fill-muted-foreground font-mono text-[9px]"
                    >
                      P{ln.node.priority}
                    </text>
                  )}

                  {/* Title */}
                  <text x={12} y={40} className="fill-foreground text-[11.5px] font-semibold">
                    {titleText}
                  </text>

                  {/* Subtitle / owner */}
                  {subText && (
                    <text x={12} y={58} className="fill-muted-foreground font-mono text-[10px]">
                      {subText}
                    </text>
                  )}
                </g>
              );
            })}
          </g>
        </svg>

        <div className="pointer-events-none absolute bottom-2 right-2 rounded border border-border bg-background/85 px-2 py-0.5 font-mono text-[10px] text-muted-foreground backdrop-blur-xs">
          拖拽平移 · 点击节点高亮血缘 ({layoutNodes.length} 节点 / {visibleEdges.length} 边)
        </div>
      </div>

      {/* Selected Node Detail Card */}
      {selectedLayoutNode && (
        <div className="rounded-lg border border-sky-500/45 bg-card p-3 shadow-xs space-y-2">
          <div className="flex items-start justify-between gap-2">
            <div className="flex flex-wrap items-center gap-1.5 font-mono text-xs">
              {selectedLayoutNode.node.kind === "goal" ? (
                <Target className="h-3.5 w-3.5 text-sky-500" />
              ) : selectedLayoutNode.node.kind === "fact" ? (
                <CheckCircle2 className="h-3.5 w-3.5 text-emerald-500" />
              ) : selectedLayoutNode.node.kind === "conclusion" ? (
                <FileCode2 className="h-3.5 w-3.5 text-violet-500" />
              ) : (
                <Cpu className="h-3.5 w-3.5 text-teal-500" />
              )}
              <span className="font-semibold">#{selectedLayoutNode.node.id}</span>
              <span className="uppercase text-muted-foreground">{selectedLayoutNode.node.kind}</span>
              <StatusBadge status={selectedLayoutNode.node.state} />
              {selectedLayoutNode.node.owner && (
                <span className="rounded border border-border bg-muted px-1.5 py-0.5 text-[10px] text-sky-700 dark:text-sky-300">
                  {selectedLayoutNode.node.owner}
                </span>
              )}
              {selectedLayoutNode.confidence && (
                <span className="rounded border border-emerald-500/35 bg-emerald-500/10 px-1.5 py-0.5 text-[10px] text-emerald-700 dark:text-emerald-300">
                  conf: {selectedLayoutNode.confidence}
                </span>
              )}
            </div>
            <button
              type="button"
              onClick={() => setSelectedId(null)}
              className="inline-flex h-5 w-5 items-center justify-center rounded border border-border text-muted-foreground hover:bg-accent hover:text-foreground cursor-pointer"
              title="关闭详情"
            >
              <X className="h-3 w-3" />
            </button>
          </div>

          <div className="text-xs font-semibold text-foreground leading-snug">{selectedLayoutNode.title}</div>
          {selectedLayoutNode.body && (
            <p className="text-xs text-muted-foreground whitespace-pre-wrap leading-relaxed [overflow-wrap:anywhere]">
              {selectedLayoutNode.body}
            </p>
          )}
          {selectedLayoutNode.evidence && (
            <div className="rounded border border-border bg-muted/40 px-2.5 py-1.5 font-mono text-[11px] text-muted-foreground whitespace-pre-wrap [overflow-wrap:anywhere]">
              evidence: {selectedLayoutNode.evidence}
            </div>
          )}
          {selectedLayoutNode.node.blocked_reason && (
            <div className="rounded border border-amber-500/40 bg-amber-500/10 px-2 py-1 font-mono text-[11px] text-amber-700 dark:text-amber-300">
              blocked: {selectedLayoutNode.node.blocked_reason}
            </div>
          )}

          {(anchorsByNode.get(selectedLayoutNode.node.id) ?? []).length > 0 && (
            <div className="flex flex-wrap gap-1 pt-1">
              {(anchorsByNode.get(selectedLayoutNode.node.id) ?? []).map((a) => {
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
      )}
    </div>
  );
}
