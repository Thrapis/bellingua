"use client";

import { useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Changes, DiffSide } from "@/components/diff-view";
import { cn } from "@/lib/utils";

type Mode = "inline" | "split";

/** localStorage key: whether side-by-side panes scroll together (on unless turned off). */
const SYNC_KEY = "compare-sync-scroll";

/** A big dialog comparing an older version of a translation with the current one.
 *  The push prompt reuses it with its own title, labels, note and buttons. */
export function CompareDialog({
  old,
  current,
  label,
  onRestore,
  onClose,
  title = "Compare with current",
  oldLabel = "This version",
  newLabel = "Current",
  note,
  footer,
  loading,
  legend,
}: {
  old: string;
  current: string;
  /** Who made the old version and when. */
  label: React.ReactNode;
  onRestore?: () => void;
  onClose: () => void;
  title?: string;
  oldLabel?: string;
  newLabel?: string;
  /** A line above the texts. */
  note?: React.ReactNode;
  /** Replaces the Restore / Close buttons. */
  footer?: React.ReactNode;
  /** The old text is still on its way. */
  loading?: boolean;
  /** How the description names the old and the new text. */
  legend?: [string, string];
}) {
  const [mode, setMode] = useState<Mode>("inline");
  const [synced, setSynced] = useState(() => {
    try {
      return localStorage.getItem(SYNC_KEY) !== "0";
    } catch {
      return true;
    }
  });
  const toggleSync = (on: boolean) => {
    setSynced(on);
    echo.current = null;
    try {
      localStorage.setItem(SYNC_KEY, on ? "1" : "0");
    } catch {
      // not remembered; fine
    }
  };
  // Side by side: scrolling one pane scrolls the other to the same relative
  // position. `echo` is the pane whose scroll we caused, so it doesn't answer back.
  const left = useRef<HTMLDivElement>(null);
  const right = useRef<HTMLDivElement>(null);
  const echo = useRef<HTMLDivElement | null>(null);
  const sync = (from: HTMLDivElement | null, to: HTMLDivElement | null) => {
    if (!from || !to || !synced) return;
    if (echo.current === from) {
      echo.current = null;
      return;
    }
    const range = from.scrollHeight - from.clientHeight;
    const top = range > 0 ? (from.scrollTop / range) * (to.scrollHeight - to.clientHeight) : 0;
    if (Math.abs(to.scrollTop - top) < 1) return;
    echo.current = to;
    to.scrollTop = top;
  };
  const same = old === current;
  const box = "min-h-0 overflow-auto whitespace-pre-wrap break-words rounded-md border bg-muted/30 p-3 text-sm leading-relaxed";
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="flex max-h-[90vh] flex-col sm:max-w-6xl">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>
            {label}. <del className="rounded-sm bg-red-500/15 px-0.5 text-red-700 dark:text-red-300">Removed</del> is only in {legend?.[0] ?? "that version"},{" "}
            <ins className="rounded-sm bg-emerald-500/20 px-0.5 text-emerald-800 no-underline dark:text-emerald-200">added</ins> only in {legend?.[1] ?? "the current one"}.
          </DialogDescription>
        </DialogHeader>
        <div className="flex items-center gap-1">
          {(["inline", "split"] as const).map((m) => (
            <Button key={m} size="sm" variant={mode === m ? "secondary" : "ghost"} onClick={() => setMode(m)}>
              {m === "inline" ? "Inline" : "Side by side"}
            </Button>
          ))}
          {mode === "split" && (
            <label className="ml-3 flex cursor-pointer items-center gap-2 text-xs">
              <Checkbox checked={synced} onCheckedChange={(v) => toggleSync(v === true)} />
              Sync scrolling
            </label>
          )}
          {same && !loading && <span className="ml-2 text-xs text-muted-foreground">The texts are the same.</span>}
        </div>
        {note}
        {loading ? (
          <div className={cn(box, "text-muted-foreground")}>Loading…</div>
        ) : mode === "inline" ? (
          <div className={box}>
            <Changes old={old} text={current} />
          </div>
        ) : (
          <div className="grid min-h-0 flex-1 gap-3 md:grid-cols-2">
            <div className="flex min-h-0 flex-col gap-1">
              <div className="text-xs text-muted-foreground">{oldLabel}</div>
              <div ref={left} onScroll={() => sync(left.current, right.current)} className={cn(box, "flex-1")}>
                {old ? <DiffSide old={old} text={current} side="old" /> : <i className="text-muted-foreground">empty</i>}
              </div>
            </div>
            <div className="flex min-h-0 flex-col gap-1">
              <div className="text-xs text-muted-foreground">{newLabel}</div>
              <div ref={right} onScroll={() => sync(right.current, left.current)} className={cn(box, "flex-1")}>
                {current ? <DiffSide old={old} text={current} side="new" /> : <i className="text-muted-foreground">empty</i>}
              </div>
            </div>
          </div>
        )}
        <DialogFooter>
          {footer ?? (
            <>
              {onRestore && !same && (
                <Button variant="outline" onClick={onRestore}>
                  Restore this version
                </Button>
              )}
              <Button onClick={onClose}>Close</Button>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
