"use client";

import { usePathname, useRouter } from "next/navigation";
import { createContext, useCallback, useContext, useEffect, useSyncExternalStore } from "react";
import type { ReactNode } from "react";
import useSWR, { mutate } from "swr";
import { api, ApiError, session, setUnauthorizedHandler } from "@/lib/api";
import type { Me } from "@/lib/api";
import { loginUrl } from "@/lib/signin";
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

async function startSession() {
  session.org = null;
  await mutate(() => true, undefined, { revalidate: false });
}

/** Returns a challenge when the account needs a second step, otherwise signs in. */
export async function signIn(email: string, password: string): Promise<{ challenge: string } | null> {
  const r = await api<{ two_factor_required?: boolean; challenge?: string }>("POST", "/auth/login", { email, password });
  if (r.two_factor_required && r.challenge) return { challenge: r.challenge };
  await startSession();
  return null;
}

export async function signInSecondStep(challenge: string, code: string) {
  await api("POST", "/auth/login/2fa", { challenge, code });
  await startSession();
}

/**
 * Creates an account and an organization of the person's own. Signs them in, unless the server wants the address
 * confirmed first: then nothing is signed in and the address the link was sent to comes back.
 */
export async function register(v: { name: string; email: string; password: string; organization: string }): Promise<{ confirmEmail: string } | null> {
  const r = await api<{ verification_required?: boolean; email?: string }>("POST", "/auth/register", v);
  if (r.verification_required) return { confirmEmail: r.email ?? v.email };
  await startSession();
  return null;
}

/** Sends the "confirm your address" message again. The answer is the same whether or not the address is waiting. */
export function resendVerification(email: string) {
  return api<{ sent: boolean; message: string }>("POST", "/auth/verify/resend", { email });
}

/** Redeems the link from the message. Harmless to do twice. */
export function confirmEmail(token: string) {
  return api<{ verified: boolean; already_verified: boolean }>("POST", "/auth/verify", { token });
}

/** Swaps the one-time cookie set by the single sign-on callback for a session. */
let exchanging: Promise<void> | null = null;
export function exchangeSso(): Promise<void> {
  // One attempt only: the ticket is single use, so a repeated call (React strict mode) must share the first.
  exchanging ??= api("POST", "/auth/oidc/exchange", {}).then(() => startSession());
  return exchanging;
}

export function RequireAuth({ children }: { children: ReactNode }) {
  const router = useRouter();
  const path = usePathname();
  const ready = useSyncExternalStore(() => () => {}, () => true, () => false);
  useEffect(() => {
    setUnauthorizedHandler(() => router.replace(loginUrl(path, window.location.search)));
    return () => setUnauthorizedHandler(() => {});
  }, [router, path]);

  const { data: me, error } = useSWR<Me>(ready ? "/me" : null, async () => {
    const url = new URL(window.location.href);
    const linked = url.searchParams.get("org");
    const fromPush = /\/incidents\/detail\/?$/.test(url.pathname) && linked &&
      /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i.test(linked);
    // Validate the requested membership before changing this tab's org.
    const org = fromPush ? linked : session.org;
    let current: Me;
    try {
      current = await api<Me>("GET", "/me", undefined, org);
    } catch (x) {
      if (!(x instanceof ApiError) || x.status !== 403 || !org) throw x;
      current = await api<Me>("GET", "/me", undefined, null);
      const previous = session.org;
      if (previous && previous !== current.org_id && current.orgs.some(o => o.id === previous)) {
        current = await api<Me>("GET", "/me", undefined, previous);
      }
    }
    if (fromPush && window.location.href === url.href) {
      url.searchParams.delete("org");
      window.history.replaceState(window.history.state, "", url);
    }
    session.org = current.org_id;
    return current;
  }, { shouldRetryOnError: false });
  const logout = useCallback(async () => {
    try {
      await api("POST", "/auth/logout");
    } catch {
      window.alert("Sign out failed. Check your connection and try again.");
      return;
    }
    session.org = null;
    await mutate(() => true, undefined, { revalidate: false });
    router.replace("/login/");
  }, [router]);

  const switchOrg = useCallback((id: string) => {
    session.org = id;
    window.location.reload();
  }, []);

  if (!ready) return <Spinner />;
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
