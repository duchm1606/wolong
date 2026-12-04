import { useOperator } from "../state/operator";
import { Kbd } from "./confluence/kbd";
import { TextField } from "./confluence/text-field";

/**
 * One filter for every task list. The text lives in the operator state, so the task list and the Task Board show
 * the same subset and a tab switch does not lose it. "/" focuses it from anywhere (see useHotkeys); Escape clears
 * it, and a second Escape leaves the field.
 */
export function TaskFilter({ shown, total }: { shown: number; total: number }) {
  const op = useOperator();
  const active = op.taskQuery.trim() !== "";
  return (
    <div className="flex flex-wrap items-center justify-end gap-x-3 gap-y-1">
      {active && (
        <span className="text-xs text-muted" role="status">
          {shown} of {total} {total === 1 ? "task" : "tasks"}
        </span>
      )}
      <div className="w-64 max-w-full">
        <TextField
          aria-label="Filter tasks"
          placeholder="Filter by name, id, host or status"
          size="sm"
          data-task-filter=""
          value={op.taskQuery}
          onChange={(e) => op.setTaskQuery(e.target.value)}
          clearable
          onClear={() => op.setTaskQuery("")}
          onKeyDown={(e) => {
            if (e.key !== "Escape") return;
            if (active) op.setTaskQuery("");
            else e.currentTarget.blur();
          }}
          suffix={active ? undefined : <Kbd keys="/" aria-label="Press slash to filter" />}
          spellCheck={false}
          autoComplete="off"
        />
      </div>
    </div>
  );
}

/** Shown in place of a list the filter emptied: says so, and offers the way back. */
export function NoMatch() {
  const op = useOperator();
  return (
    <div className="flex flex-wrap items-center gap-2 rounded-md bg-subtle px-3 py-2 text-muted">
      <span className="min-w-0 break-words">No task matches “{op.taskQuery.trim()}”.</span>
      <button type="button" className="min-h-6 text-ink underline underline-offset-2" onClick={() => op.setTaskQuery("")}>
        Clear the filter
      </button>
    </div>
  );
}
