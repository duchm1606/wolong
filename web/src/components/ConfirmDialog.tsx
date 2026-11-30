import { useEffect, useState, type ReactNode } from "react";
import { Button } from "./confluence/button";
import { Dialog } from "./confluence/dialog";
import { TextArea } from "./confluence/text-area";
import { describeError } from "../state/operator";

export interface ConfirmDialogProps {
  open: boolean;
  title: string;
  description?: ReactNode;
  confirmLabel: string;
  danger?: boolean;
  /** When set, a non-empty reason must be typed before the confirm button enables. */
  reasonLabel?: string;
  /** Runs the action. A throw keeps the dialog open and shows the error inline. */
  onConfirm: (reason: string) => Promise<void>;
  /** Maps an error to friendlier text; return undefined for the default. */
  explain?: (err: unknown) => string | undefined;
  onClose: () => void;
}

/** Explicit confirmation for consequential commands (declare_dead, stop). */
export function ConfirmDialog({ open, title, description, confirmLabel, danger, reasonLabel, onConfirm, explain, onClose }: ConfirmDialogProps) {
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (open) {
      setReason("");
      setError(null);
      setBusy(false);
    }
  }, [open]);

  const needsReason = reasonLabel !== undefined;
  const canConfirm = !busy && (!needsReason || reason.trim() !== "");

  const confirm = async () => {
    if (!canConfirm) return;
    setBusy(true);
    setError(null);
    try {
      await onConfirm(reason.trim());
      onClose();
    } catch (e) {
      setError(explain?.(e) ?? describeError(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={open}
      onOpenChange={(o) => !o && !busy && onClose()}
      title={title}
      description={description}
      closeOnBackdrop={false}
      footer={
        <>
          <Button variant="secondary" disabled={busy} onClick={onClose}>
            Cancel
          </Button>
          <Button variant={danger ? "destructive" : "primary"} loading={busy} disabled={!canConfirm} onClick={confirm}>
            {confirmLabel}
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-3">
        {needsReason && (
          <TextArea label={reasonLabel} value={reason} onChange={(e) => setReason(e.target.value)} minRows={2} maxRows={5} data-autofocus="" />
        )}
        {error && (
          <div role="alert" className="rounded-md bg-danger-soft px-3 py-2 text-danger">
            {error}
          </div>
        )}
      </div>
    </Dialog>
  );
}
