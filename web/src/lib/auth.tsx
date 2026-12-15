"use client";

import { usePathname, useRouter } from "next/navigation";
import { createContext, useCallback, useContext, useEffect, useSyncExternalStore } from "react";
import type { ReactNode } from "react";
import useSWR, { mutate } from "swr";
import { api, fetcher, session, setUnauthorizedHandler } from "@/lib/api";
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

async function startSession(token: string) {
  session.token = token;
  await mutate(() => true, undefined, { revalidate: false });
}

/** Returns a challenge when the account needs a second step, otherwise signs in. */
export async function signIn(email: string, password: string): Promise<{ challenge: string } | null> {
  const r = await api<{ token?: string; two_factor_required?: boolean; challenge?: string }>("POST", "/auth/login", { email, password });
  if (r.two_factor_required && r.challenge) return { challenge: r.challenge };
  await startSession(r.token ?? "");
  return null;
}

export async function signInSecondStep(challenge: string, code: string) {
  const r = await api<{ token: string }>("POST", "/auth/login/2fa", { challenge, code });
  await startSession(r.token);
}

/**
 * Creates an account and an organization of the person's own. Signs them in, unless the server wants the address
 * confirmed first: then nothing is signed in and the address the link was sent to comes back.
 */
export async function register(v: { name: string; email: string; password: string; organization: string }): Promise<{ confirmEmail: string } | null> {
  const r = await api<{ token?: string; verification_required?: boolean; email?: string }>("POST", "/auth/register", v);
  if (r.verification_required) return { confirmEmail: r.email ?? v.email };
  await startSession(r.token ?? "");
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
  exchanging ??= api<{ token: string }>("POST", "/auth/oidc/exchange", {}).then((r) => startSession(r.token));
  return exchanging;
}

export function RequireAuth({ children }: { children: ReactNode }) {
  const router = useRouter();
  const path = usePathname();
  // The token lives in sessionStorage, which the server render cannot see.
  const ready = useSyncExternalStore(() => () => {}, () => true, () => false);
  const token = useSyncExternalStore(() => () => {}, () => session.token, () => null);

  useEffect(() => {
    // The query is part of the address: an incident link is /incidents/detail/?id=..., and losing the id strands the person.
    if (!session.token) router.replace(loginUrl(path, window.location.search));
    setUnauthorizedHandler(() => {
      session.token = null;
      router.replace(loginUrl(path, window.location.search));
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
