"use client";

import clsx from "clsx";
import {
  Activity, BellRing, CalendarClock, ClipboardList, Cpu, Globe, HeartPulse, LayoutList, LogOut, Menu, Moon, Radar, Settings, Sun, Users, Wrench, X,
} from "lucide-react";
import Link from "next/link";
import { usePathname } from "next/navigation";
import { useState, useSyncExternalStore } from "react";
import type { ReactNode } from "react";
import { RequireAuth, useAuth } from "@/lib/auth";
import { ToastProvider } from "@/components/ui";

const nav = [
  { href: "/incidents/", label: "Incidents", icon: BellRing },
  { href: "/oncall/", label: "On-call", icon: CalendarClock },
  { href: "/services/", label: "Services", icon: LayoutList },
  { href: "/checks/", label: "Checks", icon: Radar },
  { href: "/agents/", label: "Agents", icon: Cpu },
  { href: "/heartbeats/", label: "Heartbeats", icon: HeartPulse },
  { href: "/maintenance/", label: "Maintenance", icon: Wrench },
  { href: "/status-pages/", label: "Status pages", icon: Globe },
  { href: "/team/", label: "Team", icon: Users },
  { href: "/audit/", label: "Audit log", icon: ClipboardList },
  { href: "/settings/", label: "My settings", icon: Settings },
];

function ThemeToggle() {
  const [flip, setFlip] = useState(0);
  void flip;
  const dark = useSyncExternalStore(() => () => {}, () => document.documentElement.classList.contains("dark"), () => false);
  return (
    <button
      aria-label="Toggle dark mode"
      onClick={() => {
        const next = !dark;
        document.documentElement.classList.toggle("dark", next);
        localStorage.setItem("od.theme", next ? "dark" : "light");
        setFlip((n) => n + 1);
      }}
      className="rounded-lg p-2 text-slate-500 hover:bg-slate-100 dark:hover:bg-slate-800"
    >
      {dark ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
    </button>
  );
}

function Sidebar({ onNavigate }: { onNavigate?: () => void }) {
  const path = usePathname();
  const { me, logout, switchOrg } = useAuth();
  return (
    <div className="flex h-full flex-col">
      <div className="flex items-center gap-2 px-4 py-4">
        <Activity className="h-5 w-5 text-brand-600" aria-hidden />
        <span className="font-semibold tracking-tight">OpenDuty</span>
      </div>
      {me.orgs.length > 1 && (
        <div className="px-3 pb-2">
          <label className="sr-only" htmlFor="org">Organization</label>
          <select
            id="org"
            value={me.org_id}
            onChange={(e) => switchOrg(e.target.value)}
            className="w-full rounded-lg border border-slate-300 bg-white px-2 py-1.5 text-sm dark:border-slate-700 dark:bg-slate-900"
          >
            {me.orgs.map((o) => (
              <option key={o.id} value={o.id}>{o.name}</option>
            ))}
          </select>
        </div>
      )}
      <nav className="flex-1 space-y-0.5 px-2" aria-label="Main">
        {nav.map(({ href, label, icon: Icon }) => {
          const active = path.startsWith(href.slice(0, -1));
          return (
            <Link
              key={href}
              href={href}
              onClick={onNavigate}
              aria-current={active ? "page" : undefined}
              className={clsx(
                "flex items-center gap-3 rounded-lg px-3 py-2 text-sm font-medium",
                active
                  ? "bg-brand-50 text-brand-700 dark:bg-brand-600/20 dark:text-brand-100"
                  : "text-slate-600 hover:bg-slate-100 dark:text-slate-300 dark:hover:bg-slate-800",
              )}
            >
              <Icon className="h-4 w-4" aria-hidden />
              {label}
            </Link>
          );
        })}
      </nav>
      <div className="border-t border-slate-200 p-3 dark:border-slate-800">
        <div className="mb-2 min-w-0 px-1">
          <p className="truncate text-sm font-medium">{me.user.name || me.user.email}</p>
          <p className="truncate text-xs text-slate-500">{me.role}</p>
        </div>
        <div className="flex items-center justify-between">
          <button onClick={logout} className="flex items-center gap-2 rounded-lg px-2 py-1.5 text-sm text-slate-600 hover:bg-slate-100 dark:text-slate-300 dark:hover:bg-slate-800">
            <LogOut className="h-4 w-4" aria-hidden /> Sign out
          </button>
          <ThemeToggle />
        </div>
      </div>
    </div>
  );
}

export function AppShell({ children }: { children: ReactNode }) {
  const [open, setOpen] = useState(false);
  return (
    <ToastProvider>
      <RequireAuth>
        <div className="flex min-h-screen">
          <aside className="sticky top-0 hidden h-screen w-60 shrink-0 border-r border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900 lg:block">
            <Sidebar />
          </aside>
          {open && (
            <div className="fixed inset-0 z-40 lg:hidden">
              <div className="absolute inset-0 bg-slate-950/50" onClick={() => setOpen(false)} />
              <aside className="absolute left-0 top-0 h-full w-64 bg-white dark:bg-slate-900">
                <button aria-label="Close menu" onClick={() => setOpen(false)} className="absolute right-2 top-3 rounded p-1">
                  <X className="h-4 w-4" />
                </button>
                <Sidebar onNavigate={() => setOpen(false)} />
              </aside>
            </div>
          )}
          <div className="min-w-0 flex-1">
            <header className="sticky top-0 z-30 flex items-center gap-3 border-b border-slate-200 bg-white/90 px-4 py-3 backdrop-blur dark:border-slate-800 dark:bg-slate-900/90 lg:hidden">
              <button aria-label="Open menu" onClick={() => setOpen(true)}>
                <Menu className="h-5 w-5" />
              </button>
              <span className="font-semibold">OpenDuty</span>
            </header>
            <main className="mx-auto max-w-6xl px-4 py-6 sm:px-6 lg:py-8">{children}</main>
          </div>
        </div>
      </RequireAuth>
    </ToastProvider>
  );
}
