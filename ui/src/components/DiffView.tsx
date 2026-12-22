import { useEffect, useMemo, useState, type MouseEvent } from "react";
import { flushSync } from "react-dom";
import { useI18n } from "../i18n/context";
import { parseUnifiedDiff } from "./diff";

const COLLAPSE_THRESHOLD = 400;

export default function DiffView({ diff }: { diff: string }) {
  const { t, format } = useI18n();
  const files = useMemo(() => parseUnifiedDiff(diff), [diff]);
  const [openByIndex, setOpenByIndex] = useState<boolean[]>(() =>
    files.map((file) => file.lines.length <= COLLAPSE_THRESHOLD),
  );

  useEffect(() => {
    setOpenByIndex(files.map((file) => file.lines.length <= COLLAPSE_THRESHOLD));
  }, [diff, files]);

  if (files.length === 0) {
    return <pre className="diff-preview">{diff}</pre>;
  }

  const totalAdditions = files.reduce((sum, file) => sum + file.additions, 0);
  const totalDeletions = files.reduce((sum, file) => sum + file.deletions, 0);
  const allExpanded = openByIndex.length === files.length && openByIndex.every(Boolean);

  function toggleAll() {
    const next = !allExpanded;
    setOpenByIndex(files.map(() => next));
  }

  function setFileOpen(index: number, nextOpen: boolean) {
    setOpenByIndex((current) => {
      const copy = files.map((file, i) => current[i] ?? file.lines.length <= COLLAPSE_THRESHOLD);
      copy[index] = nextOpen;
      return copy;
    });
  }

  // The location hash holds the console state, so a jump scrolls and moves
  // focus itself instead of following the anchor.
  function jumpToFile(event: MouseEvent, index: number) {
    event.preventDefault();
    flushSync(() => setFileOpen(index, true));
    const target = document.getElementById(`diff-file-${index}`);
    target?.scrollIntoView?.();
    target?.querySelector("summary")?.focus({ preventScroll: true });
  }

  return (
    <div className="diff-view">
      <div className="diff-view-header">
        <span className="diff-view-summary muted-label">
          <span>{t("detail.diff.fileCount", { count: files.length })}</span>
          <span className="diff-file-counts mono">
            <span className="diff-count-add">+{format.number(totalAdditions)}</span>
            <span className="diff-count-del">-{format.number(totalDeletions)}</span>
          </span>
        </span>
        <button type="button" className="diff-toggle-btn" onClick={toggleAll}>
          {allExpanded ? t("detail.diff.collapseAll") : t("detail.diff.expandAll")}
        </button>
      </div>
      {files.length > 1 && (
        <nav className="diff-jump-bar" aria-label={t("detail.diff.jumpToFile")}>
          {files.map((file, index) => (
            <a
              key={`jump-${file.path}-${index}`}
              className="diff-jump-link mono"
              href={`#diff-file-${index}`}
              onClick={(event) => jumpToFile(event, index)}
            >
              {file.path}
            </a>
          ))}
        </nav>
      )}
      {files.map((file, index) => {
        const isOpen = openByIndex[index] ?? file.lines.length <= COLLAPSE_THRESHOLD;
        return (
          <details
            id={`diff-file-${index}`}
            key={`${file.path}-${index}`}
            className="diff-file"
            open={isOpen}
            onToggle={(event) => setFileOpen(index, event.currentTarget.open)}
          >
            <summary className="diff-file-summary">
              <span className="diff-file-path mono">{file.path}</span>
              <span className="diff-file-counts mono" aria-label={t("detail.diff.fileSummary", { additions: format.number(file.additions), deletions: format.number(file.deletions) })}>
                <span className="diff-count-add">+{format.number(file.additions)}</span>
                <span className="diff-count-del">-{format.number(file.deletions)}</span>
              </span>
            </summary>
            <div className="diff-body mono">
              {file.lines.map((line, lineIndex) => (
                <span key={lineIndex} className={`diff-line diff-${line.kind}`}>
                  {line.text || " "}
                </span>
              ))}
            </div>
          </details>
        );
      })}
    </div>
  );
}
