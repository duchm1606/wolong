import type { Row } from "./types";

/** The text an operator might type to find a task: its title, ids, tracker ref, project, host and status. */
function haystack(row: Row): string {
  return [row.title, row.taskId, row.externalRef.kind, row.externalRef.id, row.projectId, row.homeHostId, row.status.replace(/_/g, " ")].filter(Boolean).join("\n").toLowerCase();
}

/** Case-insensitive; every whitespace-separated word of the query must appear somewhere. An empty query matches all. */
export function matchesTask(row: Row, query: string): boolean {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  if (words.length === 0) return true;
  const text = haystack(row);
  return words.every((w) => text.includes(w));
}
