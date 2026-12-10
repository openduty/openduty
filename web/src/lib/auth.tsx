"use client";

import { usePathname, useRouter } from "next/navigation";
import { createContext, useCallback, useContext, useEffect, useSyncExternalStore } from "react";
import type { ReactNode } from "react";
import useSWR, { mutate } from "swr";
import { api, fetcher, session, setUnauthorizedHandler } from "@/lib/api";
import type { Me } from "@/lib/api";
import { Spinner } from "@/components/ui";

interface AuthCtx {
  me: Me;
  logout: () => Promise<void>;
  switchOrg: (id: string) => void;
}
const Ctx = createContext<AuthCtx | null>(null);

export function useAuth(): AuthCtx {
  const c = useContext(Ctx);
  if (!c) throw new Error("useAuth outside <RequireAuth>");
  return c;
}

export async function signIn(email: string, password: string) {
  const r = await api<{ token: string }>("POST", "/auth/login", { email, password });
  session.token = r.token;
  await mutate(() => true, undefined, { revalidate: false });
}

export function RequireAuth({ children }: { children: ReactNode }) {
  const router = useRouter();
  const path = usePathname();
  // The token lives in sessionStorage, which the server render cannot see.
  const ready = useSyncExternalStore(() => () => {}, () => true, () => false);
  const token = useSyncExternalStore(() => () => {}, () => session.token, () => null);

  useEffect(() => {
    if (!session.token) router.replace(`/login/?next=${encodeURIComponent(path)}`);
    setUnauthorizedHandler(() => {
      session.token = null;
      router.replace(`/login/?next=${encodeURIComponent(path)}`);
    });
  }, [router, path]);

  const { data: me, error } = useSWR<Me>(token ? "/me" : null, fetcher, { shouldRetryOnError: false });

  const logout = useCallback(async () => {
    try {
      await api("POST", "/auth/logout");
    } catch {
      /* the token is dropped locally regardless */
    }
    session.token = null;
    session.org = null;
    await mutate(() => true, undefined, { revalidate: false });
    router.replace("/login/");
  }, [router]);

  const switchOrg = useCallback((id: string) => {
    session.org = id;
    window.location.reload();
  }, []);

  if (!ready || !token) return <Spinner />;
  if (error && !me) {
    return (
      <div className="p-10 text-center text-sm">
        <p className="mb-2 font-medium">Could not load your account.</p>
        <p className="text-slate-500">{error.message}</p>
      </div>
    );
  }
  if (!me) return <Spinner />;
  return <Ctx.Provider value={{ me, logout, switchOrg }}>{children}</Ctx.Provider>;
}
