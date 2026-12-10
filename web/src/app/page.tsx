"use client";

import { useRouter } from "next/navigation";
import { useEffect } from "react";
import { session } from "@/lib/api";

export default function Home() {
  const r = useRouter();
  useEffect(() => r.replace(session.token ? "/incidents/" : "/login/"), [r]);
  return null;
}
