"use client";

import React, { useCallback, useEffect, useState } from "react";
import {
  ChevronDown,
  ChevronRight,
  Edit3,
  Loader2,
  Plug,
  Plus,
  RefreshCw,
  Save,
  Trash2,
  Wrench,
  X,
} from "lucide-react";
import {
  deleteMCPServer,
  listMCPServers,
  probeAllMCPServers,
  probeMCPServer,
  upsertMCPServer,
} from "@/lib/api";
import { formatJson } from "@/lib/format";
import { useI18n } from "@/lib/i18n";
import type { MCPServer } from "@/lib/types";
import { ModalPortal } from "@/components/modal-portal";

function kvToLines(map?: Record<string, string>): string {
  if (!map) return "";
  return Object.entries(map)
    .map(([k, v]) => `${k}=${v}`)
    .join("\n");
}

function linesToKv(text: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim();
    if (!line || !line.includes("=")) continue;
    const idx = line.indexOf("=");
    const key = line.slice(0, idx).trim();
    const val = line.slice(idx + 1).trim();
    if (key) out[key] = val;
  }
  return out;
}

export default function MCPManagerPage() {
  const { t } = useI18n();

  const [servers, setServers] = useState<MCPServer[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const [probingMap, setProbingMap] = useState<Record<number, boolean>>({});
  const [probingAll, setProbingAll] = useState(false);
  const [deletingId, setDeletingId] = useState<number | null>(null);
  const [expandedTools, setExpandedTools] = useState<Record<number, boolean>>({});

  // Add/Edit Modal
  const [formOpen, setFormOpen] = useState(false);
  const [isEditing, setIsEditing] = useState(false);
  const [name, setName] = useState("");
  const [transport, setTransport] = useState<"stdio" | "http" | "sse">("stdio");
  const [command, setCommand] = useState("");
  const [argsText, setArgsText] = useState("");
  const [url, setUrl] = useState("");
  const [envText, setEnvText] = useState("");
  const [headersText, setHeadersText] = useState("");
  const [enabled, setEnabled] = useState(true);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);

  const loadServers = useCallback(async () => {
    setLoading(true);
    try {
      const list = await listMCPServers();
      setServers(list);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load MCP servers");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadServers();
  }, [loadServers]);

  const openNewForm = () => {
    setIsEditing(false);
    setName("");
    setTransport("stdio");
    setCommand("");
    setArgsText("");
    setUrl("");
    setEnvText("");
    setHeadersText("");
    setEnabled(true);
    setSaveError(null);
    setFormOpen(true);
  };

  const openEditForm = (srv: MCPServer) => {
    setIsEditing(true);
    setName(srv.name);
    const tr = srv.transport === "http" ? "http" : srv.transport === "sse" ? "sse" : "stdio";
    setTransport(tr);
    setCommand(srv.command || "");
    setArgsText((srv.args || []).join(" "));
    setUrl(srv.url || "");
    setEnvText(kvToLines(srv.env));
    setHeadersText(kvToLines(srv.headers));
    setEnabled(srv.enabled);
    setSaveError(null);
    setFormOpen(true);
  };

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    setSaving(true);
    setSaveError(null);
    try {
      const parsedArgs = argsText
        .split(/[\s\r\n]+/)
        .map((s) => s.trim())
        .filter(Boolean);
      await upsertMCPServer({
        name: name.trim(),
        transport,
        command: command.trim(),
        args: parsedArgs,
        url: url.trim(),
        env: linesToKv(envText),
        headers: linesToKv(headersText),
        enabled,
      });
      setFormOpen(false);
      await loadServers();
    } catch (err) {
      setSaveError(err instanceof Error ? err.message : "Failed to save MCP server");
    } finally {
      setSaving(false);
    }
  };

  const handleProbe = async (id: number) => {
    setProbingMap((prev) => ({ ...prev, [id]: true }));
    try {
      const res = await probeMCPServer(id);
      setServers((prev) => prev.map((s) => (s.id === id ? res.server : s)));
    } catch (err) {
      setError(err instanceof Error ? err.message : "Probe failed");
    } finally {
      setProbingMap((prev) => ({ ...prev, [id]: false }));
    }
  };

  const handleProbeAll = async () => {
    setProbingAll(true);
    try {
      const list = await probeAllMCPServers();
      setServers(list);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Probe all failed");
    } finally {
      setProbingAll(false);
    }
  };

  const handleDelete = async (id: number) => {
    if (!window.confirm(t("mcp.deleteConfirm"))) return;
    setDeletingId(id);
    try {
      await deleteMCPServer(id);
      await loadServers();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Delete failed");
    } finally {
      setDeletingId(null);
    }
  };

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight">{t("mcp.title")}</h1>
          <p className="mt-0.5 text-xs text-muted-foreground">{t("mcp.desc")}</p>
        </div>
        <div className="flex items-center gap-2">
          <button
            type="button"
            disabled={probingAll}
            onClick={() => void handleProbeAll()}
            className="inline-flex items-center gap-1.5 rounded-md border border-border bg-card px-3 py-1.5 text-xs font-medium hover:bg-accent disabled:opacity-50 transition-colors cursor-pointer"
          >
            {probingAll ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <RefreshCw className="h-3.5 w-3.5" />}
            {probingAll ? t("mcp.probingAll") : t("mcp.probeAll")}
          </button>
          <button
            type="button"
            onClick={openNewForm}
            className="inline-flex items-center gap-1.5 rounded-md bg-primary px-3 py-1.5 text-xs font-semibold text-primary-foreground hover:opacity-90 transition-opacity cursor-pointer"
          >
            <Plus className="h-3.5 w-3.5" />
            {t("mcp.addServer")}
          </button>
        </div>
      </div>

      {error && (
        <div className="rounded-md border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 font-mono text-xs text-rose-700 dark:text-rose-300">
          {error}
        </div>
      )}

      {loading && servers.length === 0 ? (
        <div className="flex items-center justify-center py-16 text-xs text-muted-foreground">
          <Loader2 className="mr-2 h-4 w-4 animate-spin" />
          {t("common.loading")}
        </div>
      ) : servers.length === 0 ? (
        <div className="flex flex-col items-center justify-center rounded-xl border border-dashed border-border bg-card px-6 py-16 text-center">
          <Plug className="mb-3 h-8 w-8 text-muted-foreground/50" />
          <p className="text-sm font-medium">{t("common.noData")}</p>
        </div>
      ) : (
        <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
          {servers.map((srv) => {
            const connected = srv.status === "connected";
            const probing = Boolean(probingMap[srv.id]);
            const deleting = deletingId === srv.id;
            const expanded = Boolean(expandedTools[srv.id]);
            const tools = srv.tools_cache ?? [];

            return (
              <div key={srv.id} className="rounded-xl border border-border bg-card p-4 shadow-xs space-y-3">
                <div className="flex items-start justify-between gap-2">
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <span
                        className={`h-2 w-2 rounded-full ${
                          connected
                            ? "bg-emerald-500"
                            : srv.status === "unreachable" || srv.status === "error"
                              ? "bg-amber-500"
                              : "bg-muted-foreground/50"
                        }`}
                      />
                      <span className="font-mono text-sm font-semibold">{srv.name}</span>
                      <span className="rounded border border-border bg-muted px-1.5 py-0.5 font-mono text-[10px] uppercase text-muted-foreground">
                        {srv.transport}
                      </span>
                      {srv.builtin && (
                        <span className="rounded border border-sky-500/40 bg-sky-500/10 px-1.5 py-0.5 font-mono text-[10px] text-sky-700 dark:text-sky-300">
                          {t("common.builtin")}
                        </span>
                      )}
                      {!srv.enabled && (
                        <span className="rounded border border-border bg-muted px-1.5 py-0.5 font-mono text-[10px] text-muted-foreground">
                          {t("common.disabled")}
                        </span>
                      )}
                      <span
                        className={`font-mono text-[11px] font-medium ${
                          connected ? "text-emerald-600 dark:text-emerald-400" : "text-amber-600 dark:text-amber-400"
                        }`}
                      >
                        {srv.status}
                      </span>
                    </div>

                    <div className="mt-1.5 truncate font-mono text-xs text-muted-foreground">
                      {srv.transport === "stdio"
                        ? `${srv.command} ${(srv.args || []).join(" ")}`.trim() || "-"
                        : srv.url || "-"}
                    </div>
                  </div>

                  <div className="flex items-center gap-1.5 shrink-0">
                    <button
                      type="button"
                      disabled={probing}
                      onClick={() => void handleProbe(srv.id)}
                      className="inline-flex items-center gap-1 rounded-md border border-border bg-background px-2.5 py-1.5 font-mono text-xs hover:bg-accent disabled:opacity-50 cursor-pointer"
                    >
                      {probing ? <Loader2 className="h-3 w-3 animate-spin" /> : <RefreshCw className="h-3 w-3" />}
                      {probing ? t("mcp.probing") : t("mcp.probe")}
                    </button>
                    <button
                      type="button"
                      onClick={() => openEditForm(srv)}
                      title={t("common.edit")}
                      className="inline-flex items-center justify-center rounded-md border border-border bg-background p-1.5 text-muted-foreground hover:bg-accent hover:text-foreground cursor-pointer"
                    >
                      <Edit3 className="h-3.5 w-3.5" />
                    </button>
                    {!srv.builtin && (
                      <button
                        type="button"
                        disabled={deleting}
                        onClick={() => void handleDelete(srv.id)}
                        title={t("common.delete")}
                        className="inline-flex items-center justify-center rounded-md border border-border bg-background p-1.5 text-rose-600 dark:text-rose-400 hover:bg-rose-500/10 disabled:opacity-50 cursor-pointer"
                      >
                        {deleting ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Trash2 className="h-3.5 w-3.5" />}
                      </button>
                    )}
                  </div>
                </div>

                {srv.last_error && (
                  <div className="rounded-md border border-amber-500/30 bg-amber-500/10 px-2.5 py-1.5 font-mono text-[11px] text-amber-800 dark:text-amber-300 break-all">
                    {srv.last_error}
                  </div>
                )}

                <div className="border-t border-border pt-2.5">
                  <button
                    type="button"
                    onClick={() => setExpandedTools((prev) => ({ ...prev, [srv.id]: !prev[srv.id] }))}
                    className="inline-flex items-center gap-1.5 font-mono text-xs text-muted-foreground hover:text-foreground cursor-pointer"
                  >
                    {expanded ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
                    <Wrench className="h-3 w-3" />
                    <span>
                      {tools.length} {t("mcp.toolsCount")} · {expanded ? t("mcp.hideTools") : t("mcp.showTools")}
                    </span>
                  </button>

                  {expanded && (
                    <div className="mt-2.5 space-y-2 max-h-64 overflow-y-auto pr-1">
                      {tools.length === 0 ? (
                        <div className="font-mono text-xs text-muted-foreground">{t("mcp.noTools")}</div>
                      ) : (
                        tools.map((tool) => (
                          <div key={tool.name} className="rounded-md border border-border bg-muted/30 p-2.5 space-y-1">
                            <div className="font-mono text-xs font-semibold text-sky-700 dark:text-sky-300">
                              {tool.name}
                            </div>
                            {tool.description && (
                              <p className="text-xs text-muted-foreground">{tool.description}</p>
                            )}
                            {tool.input_schema && (
                              <pre className="max-h-32 overflow-auto rounded border border-border bg-background p-2 font-mono text-[10px] text-foreground">
                                {formatJson(tool.input_schema)}
                              </pre>
                            )}
                          </div>
                        ))
                      )}
                    </div>
                  )}
                </div>
              </div>
            );
          })}
        </div>
      )}

      {/* Add / Edit Modal */}
      {formOpen && (
        <ModalPortal>
          <div className="fixed inset-0 z-50 flex items-center justify-center overflow-y-auto bg-black/60 p-4 backdrop-blur-xs">
            <div className="my-auto max-h-[calc(100vh-2rem)] w-full max-w-lg overflow-y-auto rounded-xl border border-border bg-card p-5 text-card-foreground shadow-xl">
            <div className="mb-4 flex items-center justify-between border-b border-border pb-3">
              <h2 className="text-base font-semibold">
                {isEditing ? t("mcp.editServer") : t("mcp.addServer")}
              </h2>
              <button
                type="button"
                onClick={() => setFormOpen(false)}
                className="rounded-md p-1 text-muted-foreground hover:bg-accent cursor-pointer"
              >
                <X className="h-4 w-4" />
              </button>
            </div>

            <form onSubmit={handleSave} className="space-y-3.5">
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <div>
                  <label className="mb-1 block text-xs font-medium">{t("mcp.form.name")}</label>
                  <input
                    type="text"
                    required
                    disabled={isEditing}
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                    placeholder={t("mcp.form.namePlaceholder")}
                    className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs disabled:opacity-60 focus:border-ring focus:outline-none"
                  />
                </div>

                <div>
                  <label className="mb-1 block text-xs font-medium">{t("mcp.form.transport")}</label>
                  <select
                    value={transport}
                    onChange={(e) => {
                      const v = e.target.value;
                      setTransport(v === "http" ? "http" : v === "sse" ? "sse" : "stdio");
                    }}
                    className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs focus:border-ring focus:outline-none"
                  >
                    <option value="stdio">stdio</option>
                    <option value="http">http</option>
                    <option value="sse">sse</option>
                  </select>
                </div>
              </div>

              {transport === "stdio" ? (
                <>
                  <div>
                    <label className="mb-1 block text-xs font-medium">{t("mcp.form.command")}</label>
                    <input
                      type="text"
                      value={command}
                      onChange={(e) => setCommand(e.target.value)}
                      placeholder={t("mcp.form.commandPlaceholder")}
                      className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs focus:border-ring focus:outline-none"
                    />
                  </div>
                  <div>
                    <label className="mb-1 block text-xs font-medium">{t("mcp.form.args")}</label>
                    <input
                      type="text"
                      value={argsText}
                      onChange={(e) => setArgsText(e.target.value)}
                      placeholder={t("mcp.form.argsPlaceholder")}
                      className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs focus:border-ring focus:outline-none"
                    />
                  </div>
                  <div>
                    <label className="mb-1 block text-xs font-medium">{t("mcp.form.env")}</label>
                    <textarea
                      rows={2}
                      value={envText}
                      onChange={(e) => setEnvText(e.target.value)}
                      placeholder="KEY=VALUE"
                      className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs focus:border-ring focus:outline-none"
                    />
                  </div>
                </>
              ) : (
                <>
                  <div>
                    <label className="mb-1 block text-xs font-medium">{t("mcp.form.url")}</label>
                    <input
                      type="text"
                      value={url}
                      onChange={(e) => setUrl(e.target.value)}
                      placeholder={t("mcp.form.urlPlaceholder")}
                      className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs focus:border-ring focus:outline-none"
                    />
                  </div>
                  <div>
                    <label className="mb-1 block text-xs font-medium">{t("mcp.form.headers")}</label>
                    <textarea
                      rows={2}
                      value={headersText}
                      onChange={(e) => setHeadersText(e.target.value)}
                      placeholder="Authorization=Bearer ..."
                      className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs focus:border-ring focus:outline-none"
                    />
                  </div>
                </>
              )}

              <label className="flex items-center gap-2 text-xs text-muted-foreground cursor-pointer select-none">
                <input
                  type="checkbox"
                  checked={enabled}
                  onChange={(e) => setEnabled(e.target.checked)}
                  className="h-4 w-4 rounded border-input accent-primary"
                />
                <span>{t("mcp.form.enabled")}</span>
              </label>

              {saveError && (
                <div className="rounded-md border border-rose-500/40 bg-rose-500/10 px-3 py-2 font-mono text-xs text-rose-700 dark:text-rose-300">
                  {saveError}
                </div>
              )}

              <div className="flex items-center justify-end gap-2 border-t border-border pt-3">
                <button
                  type="button"
                  onClick={() => setFormOpen(false)}
                  className="rounded-md border border-border bg-background px-3 py-1.5 text-xs font-medium hover:bg-accent cursor-pointer"
                >
                  {t("common.cancel")}
                </button>
                <button
                  type="submit"
                  disabled={saving}
                  className="inline-flex items-center gap-1.5 rounded-md bg-primary px-4 py-1.5 text-xs font-semibold text-primary-foreground hover:opacity-90 disabled:opacity-50 cursor-pointer"
                >
                  {saving ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Save className="h-3.5 w-3.5" />}
                  {saving ? t("common.saving") : t("common.save")}
                </button>
              </div>
            </form>
          </div>
        </div>
        </ModalPortal>
      )}
    </div>
  );
}
