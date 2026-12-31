"use client";

import { diffWords } from "@/lib/diff";

/** Tones of a change: green is new text, red is text that was removed. A replaced
 *  word shows both: the old one in red, struck through, then the new one in green. */
export const DIFF = {
  added: "rounded-sm bg-emerald-500/20 text-emerald-800 no-underline dark:text-emerald-200",
  removed: "rounded-sm bg-red-500/15 text-red-700 line-through decoration-red-500/60 dark:text-red-300",
};

/** The new version of a text with what changed against the old one marked. */
export function Changes({ old, text }: { old: string; text: string }) {
  if (old === text) return text;
  return diffWords(old, text).map((s, i) => {
    switch (s.kind) {
      case "added":
        return <ins key={i} className={DIFF.added}>{s.text}</ins>;
      case "removed":
        return <del key={i} className={DIFF.removed}>{s.text}</del>;
      case "replaced":
        return (
          <span key={i}>
            <del className={DIFF.removed}>{s.old}</del>
            <ins className={DIFF.added}>{s.text}</ins>
          </span>
        );
      default:
        return s.text;
    }
  });
}

/** One side of a diff: the old text with removals marked, or the new one with additions. */
export function DiffSide({ old, text, side }: { old: string; text: string; side: "old" | "new" }) {
  if (old === text) return side === "old" ? old : text;
  return diffWords(old, text).map((s, i) => {
    if (s.kind === "same") return s.text;
    if (side === "old") {
      const t = s.kind === "replaced" ? s.old : s.kind === "removed" ? s.text : "";
      return t && <del key={i} className={DIFF.removed}>{t}</del>;
    }
    return s.kind === "removed" ? null : <ins key={i} className={DIFF.added}>{s.text}</ins>;
  });
}
