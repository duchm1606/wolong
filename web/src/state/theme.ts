import { useEffect, useState } from "react";

export type ThemePref = "system" | "light" | "dark";
const KEY = "wolong.theme";

function read(): ThemePref {
  try {
    const v = window.localStorage.getItem(KEY);
    if (v === "light" || v === "dark" || v === "system") return v;
  } catch {
    /* storage unavailable */
  }
  return "system";
}

export function resolveTheme(pref: ThemePref, systemDark: boolean): "light" | "dark" {
  return pref === "system" ? (systemDark ? "dark" : "light") : pref;
}

export function useTheme(): [ThemePref, (t: ThemePref) => void] {
  const [pref, setPref] = useState<ThemePref>(read);
  useEffect(() => {
    const mq = typeof window.matchMedia === "function" ? window.matchMedia("(prefers-color-scheme: dark)") : null;
    const apply = () => document.documentElement.setAttribute("data-theme", resolveTheme(pref, mq?.matches ?? false));
    apply();
    mq?.addEventListener?.("change", apply);
    return () => mq?.removeEventListener?.("change", apply);
  }, [pref]);
  const set = (t: ThemePref) => {
    try {
      window.localStorage.setItem(KEY, t);
    } catch {
      /* storage unavailable */
    }
    setPref(t);
  };
  return [pref, set];
}
