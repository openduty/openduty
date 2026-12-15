"use client";

import clsx from "clsx";
import {
  BarChart3, Bot, BellRing, FileText, CalendarClock, ChevronRight, ClipboardList, Cpu, Filter, GitCommitHorizontal, Globe, HeartPulse, LayoutList, LogOut, Moon, PanelLeft, Plug, Radar, Settings, Sun, Target, Users, Wrench,
} from "lucide-react";
import Link from "next/link";
import { usePathname } from "next/navigation";
import { useState, useSyncExternalStore } from "react";
import type { ReactNode } from "react";
import { RequireAuth, useAuth } from "@/lib/auth";
import { ToastProvider } from "@/components/ui";

// Groups are separated by a hairline, as in the reference console.
const groups = [
  [
    { href: "/incidents/", label: "Incidents", icon: BellRing },
    { href: "/oncall/", label: "On-call", icon: CalendarClock },
    { href: "/services/", label: "Services", icon: LayoutList },
    { href: "/integrations/", label: "Integrations", icon: Plug },
    { href: "/alert-rules/", label: "Alert rules", icon: Filter },
    { href: "/changes/", label: "Changes", icon: GitCommitHorizontal },
    { href: "/analytics/", label: "Analytics", icon: BarChart3 },
    { href: "/reports/", label: "Weekly report", icon: FileText },
  ],
  [
    { href: "/checks/", label: "Checks", icon: Radar },
    { href: "/slos/", label: "SLOs", icon: Target },
    { href: "/agents/", label: "Agents", icon: Cpu },
    { href: "/heartbeats/", label: "Heartbeats", icon: HeartPulse },
    { href: "/maintenance/", label: "Maintenance", icon: Wrench },
    { href: "/status-pages/", label: "Status pages", icon: Globe },
  ],
  [
    { href: "/team/", label: "Team", icon: Users },
    { href: "/automation/", label: "Automation", icon: Bot },
    { href: "/audit/", label: "Audit log", icon: ClipboardList },
    { href: "/settings/", label: "My settings", icon: Settings },
  ],
];
const nav = groups.flat();

function ThemeToggle() {
  const [flip, setFlip] = useState(0);
  void flip;
  const dark = useSyncExternalStore(() => () => {}, () => document.documentElement.classList.contains("dark"), () => true);
  return (
    <button
      aria-label="Toggle dark mode"
      onClick={() => {
        const next = !dark;
        document.documentElement.classList.toggle("dark", next);
        localStorage.setItem("od.theme", next ? "dark" : "light");
        setFlip((n) => n + 1);
      }}
      className="rounded-md p-2 text-slate-500 hover:bg-slate-100 hover:text-slate-900 dark:hover:bg-slate-900 dark:hover:text-slate-100"
    >
      {dark ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
    </button>
  );
}

function Wordmark() {
  return <span className="font-mono text-2xl font-black tracking-tight text-brand-600 dark:text-brand-500">OPENDUTY</span>;
}

function Sidebar({ onNavigate }: { onNavigate?: () => void }) {
  const path = usePathname();
  const { me, switchOrg } = useAuth();
  return (
    <div className="flex h-full flex-col">
      <div className="px-6 py-5"><Wordmark /></div>
      {me.orgs.length > 1 && (
        <div className="px-3 pb-3">
          <label className="sr-only" htmlFor="org">Organization</label>
          <select
            id="org"
            value={me.org_id}
            onChange={(e) => switchOrg(e.target.value)}
            className="w-full rounded-md border border-slate-300 bg-white px-3 py-1.5 text-sm focus:border-slate-500 focus:outline-none focus:ring-1 focus:ring-slate-500 dark:border-slate-800 dark:bg-slate-950 dark:focus:border-slate-500"
          >
            {me.orgs.map((o) => (
              <option key={o.id} value={o.id}>{o.name}</option>
            ))}
          </select>
        </div>
      )}
      <nav className="flex-1 overflow-y-auto px-2" aria-label="Main">
        {groups.map((g, i) => (
          <div key={i} className={clsx("space-y-0.5 py-3", i > 0 && "border-t border-slate-200 dark:border-slate-800")}>
            {g.map(({ href, label, icon: Icon }) => {
              const active = path.startsWith(href.slice(0, -1));
              return (
                <Link
                  key={href}
                  href={href}
                  onClick={onNavigate}
                  aria-current={active ? "page" : undefined}
                  className={clsx(
                    "flex items-center gap-3 rounded-md px-3 py-2.5 text-sm",
                    active
                      ? "bg-slate-100 font-medium text-slate-950 dark:bg-slate-800/70 dark:text-white"
                      : "text-slate-700 hover:bg-slate-100 dark:text-slate-200 dark:hover:bg-slate-900",
                  )}
                >
                  <Icon className="h-4 w-4" aria-hidden />
                  {label}
                </Link>
              );
            })}
          </div>
        ))}
      </nav>
      <div className="border-t border-slate-200 px-6 py-3 text-center font-mono text-xs tracking-widest text-slate-500 dark:border-slate-800">
        OPENDUTY
      </div>
    </div>
  );
}

// Breadcrumb from the path: "/checks/detail/" -> Checks > Detail.
function Crumbs() {
  const path = usePathname();
  const seg = path.split("/").filter(Boolean);
  const first = nav.find((n) => n.href === `/${seg[0]}/`);
  const crumbs = seg.length ? [first?.label ?? seg[0], ...seg.slice(1).map((s) => s[0].toUpperCase() + s.slice(1))] : [];
  return (
    <ol className="flex min-w-0 items-center gap-2 text-sm text-slate-500 dark:text-slate-400" aria-label="Breadcrumb">
      {crumbs.map((c, i) => (
        <li key={i} className="flex items-center gap-2">
          {i > 0 && <ChevronRight className="h-3.5 w-3.5" aria-hidden />}
          <span className={clsx("truncate", i === crumbs.length - 1 && "text-slate-900 dark:text-slate-100")}>{c}</span>
        </li>
      ))}
    </ol>
  );
}

function UserMenu() {
  const { me, logout } = useAuth();
  const name = me.user.name || me.user.email;
  return (
    <div className="flex items-center gap-3">
      <div className="hidden text-right sm:block">
        <p className="max-w-[12rem] truncate text-sm font-medium leading-tight">{name}</p>
        <p className="text-xs leading-tight text-slate-500">{me.role}</p>
      </div>
      <span aria-hidden className="flex h-8 w-8 items-center justify-center rounded-full border border-slate-300 bg-slate-100 text-xs font-bold dark:border-slate-700 dark:bg-slate-900">
        {name.slice(0, 1).toUpperCase()}
      </span>
      <button onClick={logout} aria-label="Sign out" title="Sign out" className="rounded-md p-2 text-slate-500 hover:bg-slate-100 hover:text-slate-900 dark:hover:bg-slate-900 dark:hover:text-slate-100">
        <LogOut className="h-4 w-4" />
      </button>
    </div>
  );
}

export function AppShell({ children }: { children: ReactNode }) {
  const [open, setOpen] = useState(false); // mobile drawer
  const [collapsed, setCollapsed] = useState(false); // desktop
  return (
    <ToastProvider>
      <RequireAuth>
        <div className="flex min-h-screen">
          <aside className={clsx("sticky top-0 hidden h-screen w-64 shrink-0 border-r border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-950", collapsed ? "" : "lg:block")}>
            <Sidebar />
          </aside>
          {open && (
            <div className="fixed inset-0 z-40 lg:hidden">
              <div className="absolute inset-0 bg-black/70" onClick={() => setOpen(false)} />
              <aside className="absolute left-0 top-0 h-full w-64 border-r border-slate-800 bg-white dark:bg-slate-950">
                <Sidebar onNavigate={() => setOpen(false)} />
              </aside>
            </div>
          )}
          <div className="min-w-0 flex-1">
            <header className="flex items-center justify-between gap-3 px-4 py-4 sm:px-8">
              <div className="flex min-w-0 items-center gap-4">
                <button
                  aria-label="Toggle sidebar"
                  onClick={() => (window.matchMedia("(min-width: 1024px)").matches ? setCollapsed((c) => !c) : setOpen((o) => !o))}
                  className="rounded-md p-1.5 text-slate-600 hover:bg-slate-100 dark:text-slate-300 dark:hover:bg-slate-900"
                >
                  <PanelLeft className="h-5 w-5" />
                </button>
                <Crumbs />
              </div>
              <div className="flex items-center gap-1"><ThemeToggle /><UserMenu /></div>
            </header>
            <div className="mx-4 border-t border-slate-200 dark:border-slate-800 sm:mx-8" />
            <main className="px-4 py-8 sm:px-8">{children}</main>
          </div>
        </div>
      </RequireAuth>
    </ToastProvider>
  );
}
