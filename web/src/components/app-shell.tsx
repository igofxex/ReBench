"use client";

import React, { createContext, useCallback, useContext, useEffect, useState } from "react";
import Link from "next/link";
import { usePathname } from "next/navigation";
import {
  ArrowLeft,
  Binary,
  Brain,
  ChevronLeft,
  ChevronRight,
  Cpu,
  Database,
  Languages,
  LayoutDashboard,
  ListTodo,
  Menu,
  Moon,
  Plug,
  Settings2,
  ShieldAlert,
  Sparkles,
  Sun,
  Wrench,
  X,
} from "lucide-react";
import { getHealth, getSystemDeps, listLLMProfiles } from "@/lib/api";
import { getCached, isPageVisible, setCached } from "@/lib/cache";
import { useI18n, type TranslationKey } from "@/lib/i18n";
import { useTheme } from "@/lib/theme";
import type { DepsReport, HealthResponse, LLMProfile } from "@/lib/types";

interface AppStatusContextValue {
  health: HealthResponse | null;
  healthError: string | null;
  activeLLM: LLMProfile | null;
  depsReport: DepsReport | null;
  refreshStatus: () => Promise<void>;
}

const AppStatusContext = createContext<AppStatusContextValue>({
  health: null,
  healthError: null,
  activeLLM: null,
  depsReport: null,
  refreshStatus: async () => {},
});

export function useAppStatus() {
  return useContext(AppStatusContext);
}

interface NavItem {
  id: string;
  labelKey: TranslationKey;
  href: string;
  icon: React.ComponentType<{ className?: string }>;
}

interface NavGroup {
  id: string;
  labelKey: TranslationKey;
  items: NavItem[];
}

const NAV_GROUPS: NavGroup[] = [
  {
    id: "workspace",
    labelKey: "nav.group.workspace",
    items: [
      { id: "dashboard", labelKey: "nav.dashboard", href: "/", icon: LayoutDashboard },
      { id: "tasks", labelKey: "nav.tasks", href: "/tasks", icon: ListTodo },
      { id: "commander", labelKey: "nav.commander", href: "/commander", icon: Sparkles },
    ],
  },
  {
    id: "system",
    labelKey: "nav.group.system",
    items: [
      { id: "llm", labelKey: "nav.llm", href: "/system/llm", icon: Brain },
      { id: "mcp", labelKey: "nav.mcp", href: "/system/mcp", icon: Plug },
      { id: "intercept", labelKey: "nav.intercept", href: "/system/intercept", icon: ShieldAlert },
      { id: "deps", labelKey: "nav.deps", href: "/system/deps", icon: Wrench },
      { id: "settings", labelKey: "nav.settings", href: "/system/settings", icon: Settings2 },
    ],
  },
];

function normalizePath(pathname: string | null): string {
  if (!pathname) return "/";
  const trimmed = pathname.replace(/\/+$/, "");
  return trimmed || "/";
}

export function AppShell({ children }: { children: React.ReactNode }) {
  const pathname = usePathname();
  const normalizedPath = normalizePath(pathname);
  const isDetailPage = normalizedPath === "/tasks/detail" || normalizedPath === "/tasks/report";

  const { lang, setLang, t } = useI18n();
  const { theme, toggleTheme } = useTheme();

  const [sidebarCollapsed, setSidebarCollapsed] = useState(false);
  const [mobileDrawerOpen, setMobileDrawerOpen] = useState(false);

  const [health, setHealth] = useState<HealthResponse | null>(() => getCached<HealthResponse>("shell_health", 30_000)?.data ?? null);
  const [healthError, setHealthError] = useState<string | null>(null);
  const [activeLLM, setActiveLLM] = useState<LLMProfile | null>(() => getCached<LLMProfile | null>("shell_llm", 30_000)?.data ?? null);
  const [depsReport, setDepsReport] = useState<DepsReport | null>(() => getCached<DepsReport>("shell_deps", 60_000)?.data ?? null);

  const refreshStatus = useCallback(async (force = true) => {
    if (!force && !isPageVisible()) return;
    const cachedDeps = !force ? getCached<DepsReport>("shell_deps", 60_000) : null;
    const [hRes, llmRes, depsRes] = await Promise.allSettled([
      getHealth(),
      listLLMProfiles(),
      cachedDeps?.fresh ? Promise.resolve(cachedDeps.data) : getSystemDeps(),
    ]);

    if (hRes.status === "fulfilled") {
      setHealth(hRes.value);
      setCached("shell_health", hRes.value);
      setHealthError(null);
    } else {
      setHealth(null);
      setHealthError(hRes.reason instanceof Error ? hRes.reason.message : "Health check failed");
    }

    if (llmRes.status === "fulfilled") {
      const { profiles, active_id } = llmRes.value;
      const active = profiles.find((p) => p.is_active || p.id === active_id) ?? null;
      setActiveLLM(active);
      setCached("shell_llm", active);
    }

    if (depsRes.status === "fulfilled") {
      setDepsReport(depsRes.value);
      setCached("shell_deps", depsRes.value);
    }
  }, []);

  useEffect(() => {
    const cachedHealth = getCached<HealthResponse>("shell_health", 15_000);
    if (!cachedHealth?.fresh) {
      void refreshStatus(false);
    }
    const timer = window.setInterval(() => {
      if (isPageVisible()) {
        void refreshStatus(false);
      }
    }, 30000);
    return () => window.clearInterval(timer);
  }, [refreshStatus]);

  useEffect(() => {
    setMobileDrawerOpen(false);
  }, [normalizedPath]);

  const isNavActive = (href: string) => {
    if (href === "/") return normalizedPath === "/";
    if (href === "/tasks") return normalizedPath === "/tasks" || normalizedPath.startsWith("/tasks/");
    return normalizedPath === href || normalizedPath.startsWith(`${href}/`);
  };

  const renderNavContent = (compact: boolean) => (
    <div className="flex h-full flex-col bg-sidebar text-sidebar-foreground">
      {/* Brand */}
      <div className="flex h-12 shrink-0 items-center justify-between border-b border-sidebar-border px-3">
        <Link
          href="/"
          className="flex items-center gap-2.5 overflow-hidden"
          title={t("app.name")}
        >
          <div className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-teal-500/30 bg-teal-50 text-teal-700 dark:bg-teal-500/15 dark:text-teal-300 transition-transform duration-200 hover:scale-105">
            <Binary className="h-4 w-4" />
          </div>
          {!compact && (
            <div className="min-w-0">
              <div className="flex items-center gap-1.5">
                <span className="text-sm font-semibold tracking-tight">{t("app.name")}</span>
                <span className="rounded border border-sidebar-border bg-sidebar-accent px-1 py-0.2 font-mono text-[9px] text-muted-foreground">
                  CONSOLE
                </span>
              </div>
            </div>
          )}
        </Link>
        {!isDetailPage && (
          <button
            type="button"
            onClick={() => setSidebarCollapsed((c) => !c)}
            title={compact ? t("nav.expand") : t("nav.collapse")}
            className="hidden lg:inline-flex h-6 w-6 items-center justify-center rounded-md text-muted-foreground hover:bg-sidebar-accent hover:text-sidebar-accent-foreground cursor-pointer"
          >
            {compact ? <ChevronRight className="h-3.5 w-3.5" /> : <ChevronLeft className="h-3.5 w-3.5" />}
          </button>
        )}
      </div>

      {/* Groups */}
      <nav className="flex-1 overflow-y-auto px-2 py-3 space-y-5">
        {NAV_GROUPS.map((group) => (
          <div key={group.id} className="space-y-1">
            {!compact && (
              <div className="px-2.5 pb-1 text-[11px] font-medium uppercase tracking-wider text-muted-foreground">
                {t(group.labelKey)}
              </div>
            )}
            <div className="space-y-0.5">
              {group.items.map((item) => {
                const Icon = item.icon;
                const active = isNavActive(item.href);
                const badgeAlert =
                  (item.id === "llm" && !activeLLM) ||
                  (item.id === "deps" && depsReport !== null && !depsReport.ready);
                return (
                  <Link
                    key={item.id}
                    href={item.href}
                    title={compact ? t(item.labelKey) : undefined}
                    className={`flex items-center gap-2.5 rounded-md px-2.5 py-2 text-xs font-medium transition-colors ${
                      active
                        ? "bg-sidebar-accent text-sidebar-accent-foreground font-semibold"
                        : "text-muted-foreground hover:bg-sidebar-accent/60 hover:text-sidebar-foreground"
                    } ${compact ? "justify-center px-2" : ""}`}
                  >
                    <Icon className="h-4 w-4 shrink-0" />
                    {!compact && (
                      <span className="flex-1 truncate">{t(item.labelKey)}</span>
                    )}
                    {!compact && badgeAlert && (
                      <span className="h-1.5 w-1.5 rounded-full bg-amber-500 shrink-0" />
                    )}
                  </Link>
                );
              })}
            </div>
          </div>
        ))}
      </nav>

      {/* Footer status */}
      <div className="shrink-0 border-t border-sidebar-border p-2.5">
        {!compact ? (
          <div className="flex items-center justify-between rounded-md bg-sidebar-accent/50 px-2.5 py-2 text-[11px] text-muted-foreground">
            <span className="flex items-center gap-1.5 font-mono">
              <Cpu className="h-3.5 w-3.5" />
              {depsReport?.os ? depsReport.os : "rebench"}
            </span>
            <span
              className={`font-mono ${
                depsReport?.ready ? "text-emerald-600 dark:text-emerald-400" : "text-amber-600 dark:text-amber-400"
              }`}
            >
              {depsReport ? (depsReport.ready ? t("dash.kpi.ready") : t("dash.kpi.incomplete")) : "..."}
            </span>
          </div>
        ) : (
          <div className="flex justify-center py-1" title={depsReport?.ready ? t("dash.kpi.ready") : t("dash.kpi.incomplete")}>
            <span
              className={`h-2 w-2 rounded-full ${
                depsReport?.ready ? "bg-emerald-500" : "bg-amber-500"
              }`}
            />
          </div>
        )}
      </div>
    </div>
  );

  return (
    <AppStatusContext.Provider
      value={{
        health,
        healthError,
        activeLLM,
        depsReport,
        refreshStatus,
      }}
    >
      <div className="flex min-h-screen bg-background text-foreground">
        {/* Desktop Persistent Sidebar (hidden by default on /tasks/detail for full-bleed workbench) */}
        {!isDetailPage && (
          <aside
            className={`hidden lg:block shrink-0 border-r border-sidebar-border transition-[width] duration-200 ${
              sidebarCollapsed ? "w-14" : "w-56"
            }`}
          >
            <div className="sticky top-0 h-screen">{renderNavContent(sidebarCollapsed)}</div>
          </aside>
        )}

        {/* Mobile / Detail Overlay Drawer */}
        {mobileDrawerOpen && (
          <div className="fixed inset-0 z-50 flex">
            <div
              className="fixed inset-0 bg-black/50 backdrop-blur-xs"
              onClick={() => setMobileDrawerOpen(false)}
            />
            <aside className="relative z-10 w-60 max-w-[80vw] border-r border-sidebar-border bg-sidebar shadow-xl">
              <button
                type="button"
                onClick={() => setMobileDrawerOpen(false)}
                className="absolute right-2.5 top-3 rounded-md p-1 text-muted-foreground hover:bg-sidebar-accent cursor-pointer"
                aria-label={t("common.close")}
              >
                <X className="h-4 w-4" />
              </button>
              {renderNavContent(false)}
            </aside>
          </div>
        )}

        {/* Main Column */}
        <div className="flex min-w-0 flex-1 flex-col">
          {/* Sticky Top Bar */}
          <header className="sticky top-0 z-30 flex h-12 shrink-0 items-center justify-between gap-2 border-b border-border bg-background/80 px-3 backdrop-blur-md lg:px-5">
            <div className="flex min-w-0 items-center gap-2">
              <button
                type="button"
                onClick={() => setMobileDrawerOpen(true)}
                className={`inline-flex h-8 w-8 items-center justify-center rounded-md border border-border bg-card text-muted-foreground hover:text-foreground cursor-pointer ${
                  isDetailPage ? "inline-flex" : "lg:hidden"
                }`}
                title="Menu"
              >
                <Menu className="h-4 w-4" />
              </button>

              {isDetailPage ? (
                <Link
                  href="/tasks"
                  className="inline-flex items-center gap-1.5 rounded-md border border-border bg-card px-2.5 py-1 text-xs font-medium text-foreground hover:bg-accent transition-colors"
                >
                  <ArrowLeft className="h-3.5 w-3.5" />
                  <span>{t("nav.backToTasks")}</span>
                </Link>
              ) : (
                <div className="hidden sm:flex items-center gap-2 text-xs text-muted-foreground truncate">
                  <span className="font-medium text-foreground">{t("app.name")}</span>
                  <span>/</span>
                  <span className="truncate">{t("app.subtitle")}</span>
                </div>
              )}
            </div>

            {/* Right Controls: API + PG Pill, Active LLM Pill, Language, Theme */}
            <div className="flex items-center gap-2 shrink-0">
              {/* API & PostgreSQL status pill */}
              <div
                className="hidden md:flex items-center gap-2 rounded-md border border-border bg-card px-2.5 py-1 font-mono text-[11px]"
                title={healthError ?? undefined}
              >
                <span
                  className={`h-2 w-2 rounded-full ${
                    health?.ok ? "bg-emerald-500" : healthError ? "bg-rose-500" : "bg-amber-500 animate-pulse"
                  }`}
                />
                <span className="text-muted-foreground">{t("header.api")}</span>
                <span
                  className={
                    health?.ok
                      ? "text-emerald-600 dark:text-emerald-400 font-medium"
                      : healthError
                        ? "text-rose-600 dark:text-rose-400 font-medium"
                        : "text-amber-600 dark:text-amber-400"
                  }
                >
                  {health?.ok ? t("header.online") : healthError ? t("header.offline") : t("header.checking")}
                </span>
                <span className="text-border">|</span>
                <Database className="h-3 w-3 text-muted-foreground" />
                <span
                  className={
                    health?.db
                      ? "text-emerald-600 dark:text-emerald-400 font-medium"
                      : "text-rose-600 dark:text-rose-400 font-medium"
                  }
                >
                  {health?.db ? t("header.pgReady") : t("header.dbDown")}
                </span>
              </div>

              {/* Active LLM pill */}
              <Link
                href="/system/llm"
                className={`inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1 text-xs font-medium transition-colors ${
                  activeLLM
                    ? "border-border bg-card text-foreground hover:bg-accent"
                    : "border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300 hover:bg-amber-500/20"
                }`}
              >
                <Brain className="h-3.5 w-3.5 shrink-0" />
                <span className="max-w-[150px] truncate font-mono text-[11px]">
                  {activeLLM ? `${activeLLM.model}` : t("header.llmUnconfigured")}
                </span>
              </Link>

              {/* Language Switcher */}
              <button
                type="button"
                onClick={() => setLang(lang === "zh" ? "en" : "zh")}
                title={t("header.toggleLang")}
                className="inline-flex items-center gap-1 rounded-md border border-border bg-card px-2 py-1 text-xs font-medium text-foreground hover:bg-accent transition-colors cursor-pointer"
              >
                <Languages className="h-3.5 w-3.5 text-muted-foreground" />
                <span className="font-mono text-[11px]">{lang === "zh" ? "中文" : "EN"}</span>
              </button>

              {/* Theme Switcher */}
              <button
                type="button"
                onClick={toggleTheme}
                title={t("header.toggleTheme")}
                className="inline-flex items-center gap-1 rounded-md border border-border bg-card px-2 py-1 text-xs font-medium text-foreground hover:bg-accent transition-colors cursor-pointer"
              >
                {theme === "dark" ? (
                  <>
                    <Sun className="h-3.5 w-3.5 text-amber-400" />
                    <span className="hidden sm:inline text-[11px]">{t("header.themeLight")}</span>
                  </>
                ) : (
                  <>
                    <Moon className="h-3.5 w-3.5 text-slate-600" />
                    <span className="hidden sm:inline text-[11px]">{t("header.themeDark")}</span>
                  </>
                )}
              </button>
            </div>
          </header>

          {/* Page Body */}
          {isDetailPage ? (
            <main className="rb-enter min-h-0 flex-1 overflow-hidden">{children}</main>
          ) : (
            <main className="min-h-0 flex-1 overflow-x-hidden p-4 md:p-6">
              <div className="rb-enter mx-auto max-w-[1600px]">{children}</div>
            </main>
          )}
        </div>
      </div>
    </AppStatusContext.Provider>
  );
}
