"use client";

import React, { useCallback, useEffect, useMemo, useState } from "react";
import {
  CheckCircle2,
  Edit3,
  Loader2,
  Plus,
  RefreshCw,
  Save,
  Search,
  ShieldAlert,
  ShieldCheck,
  Trash2,
  X,
} from "lucide-react";
import { deleteInterceptRule, getSettings, listInterceptRules, updateSettings, upsertInterceptRule } from "@/lib/api";
import { useI18n } from "@/lib/i18n";
import type { AppSettings, InterceptRule } from "@/lib/types";
import { StatusBadge } from "@/components/status-badge";
import { ModalPortal } from "@/components/modal-portal";

export default function InterceptRulesPage() {
  const { t } = useI18n();

  const [rules, setRules] = useState<InterceptRule[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [search, setSearch] = useState("");
  const [actionFilter, setActionFilter] = useState<string>("all");
  const [togglingId, setTogglingId] = useState<number | null>(null);
  const [deletingId, setDeletingId] = useState<number | null>(null);
  const [settings, setSettings] = useState<AppSettings | null>(null);
  const [permSaving, setPermSaving] = useState(false);

  // Add/Edit Modal
  const [formOpen, setFormOpen] = useState(false);
  const [editingId, setEditingId] = useState<number | undefined>(undefined);
  const [name, setName] = useState("");
  const [toolName, setToolName] = useState("*");
  const [pattern, setPattern] = useState("");
  const [isRegex, setIsRegex] = useState(true);
  const [action, setAction] = useState<"allow" | "deny" | "ask">("ask");
  const [priority, setPriority] = useState(100);
  const [enabled, setEnabled] = useState(true);
  const [description, setDescription] = useState("");
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);

  const loadRules = useCallback(async () => {
    setLoading(true);
    try {
      const [list, st] = await Promise.all([listInterceptRules(), getSettings()]);
      setRules(list);
      setSettings(st);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load intercept rules");
    } finally {
      setLoading(false);
    }
  }, []);

  const handlePermissionModeChange = async (mode: string) => {
    if (!settings || permSaving) return;
    setPermSaving(true);
    setError(null);
    try {
      const saved = await updateSettings({ ...settings, permission_mode: mode });
      setSettings(saved);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to switch permission mode");
    } finally {
      setPermSaving(false);
    }
  };

  useEffect(() => {
    void loadRules();
  }, [loadRules]);

  const filteredRules = useMemo(() => {
    const q = search.trim().toLowerCase();
    return rules.filter((r) => {
      if (actionFilter !== "all" && r.action.toLowerCase() !== actionFilter) return false;
      if (!q) return true;
      return (
        r.name.toLowerCase().includes(q) ||
        r.tool_name.toLowerCase().includes(q) ||
        r.pattern.toLowerCase().includes(q) ||
        r.description.toLowerCase().includes(q)
      );
    });
  }, [rules, search, actionFilter]);

  const openNewForm = () => {
    setEditingId(undefined);
    setName("");
    setToolName("*");
    setPattern("");
    setIsRegex(true);
    setAction("ask");
    setPriority(100);
    setEnabled(true);
    setDescription("");
    setSaveError(null);
    setFormOpen(true);
  };

  const openEditForm = (rule: InterceptRule) => {
    setEditingId(rule.id);
    setName(rule.name);
    setToolName(rule.tool_name || "*");
    setPattern(rule.pattern);
    setIsRegex(rule.is_regex);
    setAction(rule.action === "allow" ? "allow" : rule.action === "deny" ? "deny" : "ask");
    setPriority(rule.priority);
    setEnabled(rule.enabled);
    setDescription(rule.description || "");
    setSaveError(null);
    setFormOpen(true);
  };

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    setSaving(true);
    setSaveError(null);
    try {
      await upsertInterceptRule({
        id: editingId,
        name: name.trim(),
        tool_name: toolName.trim() || "*",
        pattern: pattern.trim(),
        is_regex: isRegex,
        action,
        priority: Number(priority) || 0,
        enabled,
        description: description.trim(),
      });
      setFormOpen(false);
      await loadRules();
    } catch (err) {
      setSaveError(err instanceof Error ? err.message : "Failed to save rule");
    } finally {
      setSaving(false);
    }
  };

  const handleToggleEnabled = async (rule: InterceptRule) => {
    setTogglingId(rule.id);
    setError(null);
    try {
      await upsertInterceptRule({
        id: rule.id,
        name: rule.name,
        tool_name: rule.tool_name || "*",
        pattern: rule.pattern,
        is_regex: rule.is_regex,
        action: rule.action === "allow" ? "allow" : rule.action === "deny" ? "deny" : "ask",
        priority: rule.priority,
        enabled: !rule.enabled,
        description: rule.description,
      });
      await loadRules();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to toggle rule");
    } finally {
      setTogglingId(null);
    }
  };

  const handleDelete = async (id: number) => {
    if (!window.confirm(t("guard.deleteConfirm"))) return;
    setDeletingId(id);
    setError(null);
    try {
      await deleteInterceptRule(id);
      await loadRules();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to delete rule");
    } finally {
      setDeletingId(null);
    }
  };

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight">{t("guard.title")}</h1>
          <p className="mt-0.5 text-xs text-muted-foreground">{t("guard.desc")}</p>
        </div>
        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={() => void loadRules()}
            className="inline-flex items-center gap-1.5 rounded-md border border-border bg-card px-3 py-1.5 text-xs font-medium hover:bg-accent transition-colors cursor-pointer"
          >
            <RefreshCw className="h-3.5 w-3.5" />
            {t("common.refresh")}
          </button>
          <button
            type="button"
            onClick={openNewForm}
            className="inline-flex items-center gap-1.5 rounded-md bg-primary px-3 py-1.5 text-xs font-semibold text-primary-foreground hover:opacity-90 transition-opacity cursor-pointer"
          >
            <Plus className="h-3.5 w-3.5" />
            {t("guard.addRule")}
          </button>
        </div>
      </div>

      {/* Permission Mode Selector */}
      {settings && (
        <section className="rounded-xl border border-border bg-card p-4 shadow-xs space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <ShieldCheck className="h-4 w-4 text-primary" />
              <span className="text-sm font-semibold">{t("perm.title")}</span>
            </div>
            <span className="text-[11px] text-muted-foreground">{t("perm.desc")}</span>
          </div>
          <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
            {(
              [
                { id: "full_auto", title: t("perm.fullAuto"), desc: t("perm.fullAutoDesc") },
                { id: "balanced", title: t("perm.balanced"), desc: t("perm.balancedDesc") },
                { id: "strict", title: t("perm.strict"), desc: t("perm.strictDesc") },
              ] as const
            ).map((opt) => {
              const active = (settings.permission_mode || "balanced") === opt.id;
              return (
                <button
                  key={opt.id}
                  type="button"
                  disabled={permSaving}
                  onClick={() => void handlePermissionModeChange(opt.id)}
                  className={`rounded-lg border p-3 text-left transition-all cursor-pointer ${
                    active
                      ? "border-primary bg-accent text-accent-foreground ring-1 ring-primary/30"
                      : "border-border bg-background hover:bg-accent/50"
                  }`}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-xs font-semibold">{opt.title}</span>
                    {active && <CheckCircle2 className="h-4 w-4 text-primary shrink-0" />}
                  </div>
                  <p className="mt-1 text-[11px] text-muted-foreground leading-relaxed">{opt.desc}</p>
                </button>
              );
            })}
          </div>
        </section>
      )}

      {error && (
        <div className="rounded-md border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 font-mono text-xs text-rose-700 dark:text-rose-300">
          {error}
        </div>
      )}

      <section className="rounded-xl border border-border bg-card shadow-xs">
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border bg-muted/20 px-4 py-3">
          <div className="flex items-center gap-1">
            {(["all", "ask", "deny", "allow"] as const).map((act) => (
              <button
                key={act}
                type="button"
                onClick={() => setActionFilter(act)}
                className={`rounded-md px-2.5 py-1 text-xs font-medium transition-colors cursor-pointer ${
                  actionFilter === act
                    ? "bg-primary text-primary-foreground"
                    : "text-muted-foreground hover:bg-accent hover:text-foreground"
                }`}
              >
                {act === "all" ? t("common.all") : t(`status.${act}` as Parameters<typeof t>[0])}
              </button>
            ))}
          </div>

          <div className="relative min-w-[220px] flex-1 sm:flex-initial">
            <Search className="pointer-events-none absolute left-2.5 top-2 h-3.5 w-3.5 text-muted-foreground" />
            <input
              type="text"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder={t("guard.searchPlaceholder")}
              className="w-full rounded-md border border-input bg-background pl-8 pr-3 py-1.5 text-xs text-foreground placeholder:text-muted-foreground focus:border-ring focus:outline-none"
            />
          </div>
        </div>

        {loading && rules.length === 0 ? (
          <div className="flex items-center justify-center py-16 text-xs text-muted-foreground">
            <Loader2 className="mr-2 h-4 w-4 animate-spin" />
            {t("common.loading")}
          </div>
        ) : filteredRules.length === 0 ? (
          <div className="flex flex-col items-center justify-center py-16 text-center">
            <ShieldAlert className="mb-2 h-8 w-8 text-muted-foreground/50" />
            <p className="text-sm font-medium">{t("common.noData")}</p>
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left border-collapse">
              <thead>
                <tr className="border-b border-border bg-muted/30 font-mono text-[11px] uppercase tracking-wider text-muted-foreground">
                  <th className="px-4 py-2.5">{t("guard.col.name")}</th>
                  <th className="px-4 py-2.5">{t("guard.col.tool")}</th>
                  <th className="px-4 py-2.5">{t("guard.col.pattern")}</th>
                  <th className="px-4 py-2.5">{t("guard.col.action")}</th>
                  <th className="px-4 py-2.5">{t("guard.col.priority")}</th>
                  <th className="px-4 py-2.5">{t("guard.col.enabled")}</th>
                  <th className="px-4 py-2.5 text-right">{t("common.action")}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-border text-xs">
                {filteredRules.map((rule) => {
                  const toggling = togglingId === rule.id;
                  const deleting = deletingId === rule.id;
                  return (
                    <tr key={rule.id} className="hover:bg-muted/30 transition-colors">
                      <td className="px-4 py-3 max-w-[240px]">
                        <div className="flex items-center gap-1.5">
                          <span className="font-mono font-semibold truncate">{rule.name}</span>
                          {rule.builtin && (
                            <span className="rounded border border-sky-500/40 bg-sky-500/10 px-1.5 py-0.5 font-mono text-[10px] text-sky-700 dark:text-sky-300 shrink-0">
                              {t("common.builtin")}
                            </span>
                          )}
                        </div>
                        {rule.description && (
                          <p className="mt-0.5 text-[11px] text-muted-foreground truncate" title={rule.description}>
                            {rule.description}
                          </p>
                        )}
                      </td>
                      <td className="px-4 py-3 font-mono text-muted-foreground">{rule.tool_name || "*"}</td>
                      <td className="px-4 py-3 max-w-[260px]">
                        <div className="flex items-center gap-1.5">
                          <span className="rounded border border-border bg-muted px-1 py-0.5 font-mono text-[10px] text-muted-foreground shrink-0">
                            {rule.is_regex ? t("guard.regexBadge") : t("guard.substrBadge")}
                          </span>
                          <code className="truncate font-mono text-foreground" title={rule.pattern}>
                            {rule.pattern}
                          </code>
                        </div>
                      </td>
                      <td className="px-4 py-3">
                        <StatusBadge status={rule.action} />
                      </td>
                      <td className="px-4 py-3 font-mono text-muted-foreground">{rule.priority}</td>
                      <td className="px-4 py-3">
                        <button
                          type="button"
                          disabled={toggling}
                          onClick={() => void handleToggleEnabled(rule)}
                          className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 font-mono text-[11px] font-medium transition-colors cursor-pointer ${
                            rule.enabled
                              ? "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
                              : "border-border bg-muted text-muted-foreground"
                          }`}
                        >
                          {toggling && <Loader2 className="h-3 w-3 animate-spin" />}
                          {rule.enabled ? t("common.enabled") : t("common.disabled")}
                        </button>
                      </td>
                      <td className="px-4 py-3 text-right whitespace-nowrap">
                        <div className="inline-flex items-center gap-1">
                          <button
                            type="button"
                            onClick={() => openEditForm(rule)}
                            title={t("common.edit")}
                            className="inline-flex items-center justify-center rounded-md border border-border bg-background p-1.5 text-muted-foreground hover:bg-accent hover:text-foreground cursor-pointer"
                          >
                            <Edit3 className="h-3.5 w-3.5" />
                          </button>
                          {!rule.builtin && (
                            <button
                              type="button"
                              disabled={deleting}
                              onClick={() => void handleDelete(rule.id)}
                              title={t("common.delete")}
                              className="inline-flex items-center justify-center rounded-md border border-border bg-background p-1.5 text-rose-600 dark:text-rose-400 hover:bg-rose-500/10 disabled:opacity-50 cursor-pointer"
                            >
                              {deleting ? (
                                <Loader2 className="h-3.5 w-3.5 animate-spin" />
                              ) : (
                                <Trash2 className="h-3.5 w-3.5" />
                              )}
                            </button>
                          )}
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>

      {/* Add / Edit Modal */}
      {formOpen && (
        <ModalPortal>
          <div className="fixed inset-0 z-50 flex items-center justify-center overflow-y-auto bg-black/60 p-4 backdrop-blur-xs">
            <div className="my-auto max-h-[calc(100vh-2rem)] w-full max-w-lg overflow-y-auto rounded-xl border border-border bg-card p-5 text-card-foreground shadow-xl">
            <div className="mb-4 flex items-center justify-between border-b border-border pb-3">
              <h2 className="text-base font-semibold">
                {editingId ? t("guard.editRule") : t("guard.addRule")}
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
                  <label className="mb-1 block text-xs font-medium">{t("guard.form.name")}</label>
                  <input
                    type="text"
                    required
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                    placeholder={t("guard.form.namePlaceholder")}
                    className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs focus:border-ring focus:outline-none"
                  />
                </div>
                <div>
                  <label className="mb-1 block text-xs font-medium">{t("guard.form.toolName")}</label>
                  <input
                    type="text"
                    value={toolName}
                    onChange={(e) => setToolName(e.target.value)}
                    placeholder="*"
                    className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs focus:border-ring focus:outline-none"
                  />
                  <p className="mt-1 text-[11px] text-muted-foreground">{t("guard.form.toolNameHint")}</p>
                </div>
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium">{t("guard.form.pattern")}</label>
                <input
                  type="text"
                  required
                  value={pattern}
                  onChange={(e) => setPattern(e.target.value)}
                  placeholder={t("guard.form.patternPlaceholder")}
                  className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs focus:border-ring focus:outline-none"
                />
              </div>

              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <div>
                  <label className="mb-1 block text-xs font-medium">{t("guard.form.action")}</label>
                  <select
                    value={action}
                    onChange={(e) => {
                      const v = e.target.value;
                      setAction(v === "allow" ? "allow" : v === "deny" ? "deny" : "ask");
                    }}
                    className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs focus:border-ring focus:outline-none"
                  >
                    <option value="ask">ask ({t("status.ask")})</option>
                    <option value="deny">deny ({t("status.deny")})</option>
                    <option value="allow">allow ({t("status.allow")})</option>
                  </select>
                </div>
                <div>
                  <label className="mb-1 block text-xs font-medium">{t("guard.form.priority")}</label>
                  <input
                    type="number"
                    value={priority}
                    onChange={(e) => setPriority(Number(e.target.value) || 0)}
                    className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs focus:border-ring focus:outline-none"
                  />
                </div>
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium">{t("guard.form.description")}</label>
                <input
                  type="text"
                  value={description}
                  onChange={(e) => setDescription(e.target.value)}
                  placeholder={t("guard.form.descriptionPlaceholder")}
                  className="w-full rounded-md border border-input bg-background px-3 py-2 text-xs focus:border-ring focus:outline-none"
                />
              </div>

              <div className="flex flex-wrap items-center gap-5 pt-1">
                <label className="flex items-center gap-2 text-xs text-muted-foreground cursor-pointer select-none">
                  <input
                    type="checkbox"
                    checked={isRegex}
                    onChange={(e) => setIsRegex(e.target.checked)}
                    className="h-4 w-4 rounded border-input accent-primary"
                  />
                  <span>{t("guard.form.isRegex")}</span>
                </label>

                <label className="flex items-center gap-2 text-xs text-muted-foreground cursor-pointer select-none">
                  <input
                    type="checkbox"
                    checked={enabled}
                    onChange={(e) => setEnabled(e.target.checked)}
                    className="h-4 w-4 rounded border-input accent-primary"
                  />
                  <span>{t("guard.form.enabled")}</span>
                </label>
              </div>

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
