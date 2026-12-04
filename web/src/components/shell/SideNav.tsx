import type { KeyboardEvent } from "react";

export interface NavItem<T extends string> {
  value: T;
  label: string;
  /** How many things wait in that section; left out when the section has no such number. */
  count?: number;
}

/**
 * The sections as a column of tabs down the left side. Up and Down move and select, Home and End jump to the ends;
 * only the selected tab is in the Tab order, as in any tab list.
 */
export function SideNav<T extends string>({ items, value, onChange, controls, label }: { items: NavItem<T>[]; value: T; onChange: (v: T) => void; controls: string; label: string }) {
  const move = (e: KeyboardEvent<HTMLDivElement>) => {
    const at = items.findIndex((i) => i.value === value);
    const to = e.key === "ArrowDown" ? (at + 1) % items.length : e.key === "ArrowUp" ? (at - 1 + items.length) % items.length : e.key === "Home" ? 0 : e.key === "End" ? items.length - 1 : -1;
    if (to < 0) return;
    e.preventDefault();
    onChange(items[to]!.value);
    e.currentTarget.querySelectorAll<HTMLElement>('[role="tab"]')[to]?.focus();
  };
  return (
    <div role="tablist" aria-label={label} aria-orientation="vertical" className="wl-nav" onKeyDown={move}>
      {items.map((i) => {
        const selected = i.value === value;
        return (
          <button key={i.value} type="button" role="tab" id={`tab-${i.value}`} aria-selected={selected} aria-controls={controls} tabIndex={selected ? 0 : -1} className="wl-nav__item" onClick={() => onChange(i.value)}>
            <span className="min-w-0 truncate">{i.label}</span>
            {i.count !== undefined && <span className="wl-nav__count">{i.count}</span>}
          </button>
        );
      })}
    </div>
  );
}
