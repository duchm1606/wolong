import type { InboxItem, Row } from "../lib/types";
import { Decisions } from "./Decisions";

/** The Decision Inbox tab: the same decision cards as the landing view, plus an empty state. */
export function DecisionInbox({ items, rows }: { items: InboxItem[]; rows: Row[] }) {
  return <Decisions items={items} rows={rows} title="Decision Inbox" showEmpty />;
}
