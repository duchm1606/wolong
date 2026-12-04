import { useEffect } from "react";
import type { SectionId } from "./operator";

/** A keystroke meant for a field, a list widget or a dialog is never a shortcut. */
function typingOrBusy(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (target.isContentEditable) return true;
  if (["INPUT", "TEXTAREA", "SELECT"].includes(target.tagName)) return true;
  return document.querySelector("dialog[open], [role=dialog]") !== null;
}

const decisionCards = () => [...document.querySelectorAll<HTMLElement>("[data-decision-id]")];

/** Moves focus into the next / previous decision card: its selected choice when it has one, else its first control. */
function focusDecision(step: 1 | -1): boolean {
  const cards = decisionCards();
  if (cards.length === 0) return false;
  const here = cards.findIndex((c) => c.contains(document.activeElement));
  const next = here === -1 ? (step === 1 ? 0 : cards.length - 1) : Math.min(cards.length - 1, Math.max(0, here + step));
  const card = cards[next]!;
  const target = card.querySelector<HTMLElement>('[role="option"][tabindex="0"]') ?? card.querySelector<HTMLElement>("button:not([disabled])");
  card.scrollIntoView?.({ block: "nearest" });
  target?.focus();
  return true;
}

function focusFilter(): boolean {
  const field = document.querySelector<HTMLInputElement>("[data-task-filter]");
  if (!field) return false;
  field.focus();
  field.select();
  return true;
}

/**
 * The few shortcuts an operator repeats all day:
 *   /      focus the task filter (from a section without one, go to the task list first)
 *   n, p   next / previous open decision (from a section that shows none, go to the Decision Inbox first)
 * They only move focus. Nothing here rules, stops or archives anything.
 */
export function useHotkeys(opts: { section: SectionId; goto: (s: SectionId) => void; hasDecisions: boolean }): void {
  const { section, goto, hasDecisions } = opts;
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey || e.isComposing || typingOrBusy(e.target)) return;
      // A focused choice already uses n/p-free keys (digits, arrows); letters are free everywhere.
      if (e.key === "/") {
        e.preventDefault();
        if (!focusFilter()) {
          goto("orchestration");
          requestAnimationFrame(() => requestAnimationFrame(focusFilter));
        }
      } else if ((e.key === "n" || e.key === "p") && hasDecisions) {
        e.preventDefault();
        const step = e.key === "n" ? 1 : -1;
        if (!focusDecision(step)) {
          goto("inbox");
          requestAnimationFrame(() => requestAnimationFrame(() => focusDecision(step)));
        }
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [section, goto, hasDecisions]);
}
