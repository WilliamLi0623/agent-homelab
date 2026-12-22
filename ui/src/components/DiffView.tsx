import { memo, useCallback, useMemo, useState, type MouseEvent } from "react";
import { flushSync } from "react-dom";
import type { DiffViewProps } from "../contracts";
import { useI18n } from "../i18n/context";
import { Button } from "../ui/Button";
import { CodeText } from "../ui/CodeText";
import { Icon } from "../ui/Icon";
import { ScrollRegion } from "../ui/ScrollRegion";
import { useWide } from "../ui/useMediaQuery";
import { parseUnifiedDiff, type DiffFile } from "./diff";
import "./diff.css";

const COLLAPSE_THRESHOLD = 400;
const MANY_FILES = 8;

function initialOpen(files: DiffFile[], wide: boolean): boolean[] {
  const allClosed = files.length > MANY_FILES || (!wide && files.length > 1);
  return files.map((file) => !allClosed && file.lines.length <= COLLAPSE_THRESHOLD);
}

export default function DiffView({ diff }: DiffViewProps) {
  const { t } = useI18n();
  const wide = useWide();
  const files = useMemo(() => parseUnifiedDiff(diff), [diff]);
  // The page width sets only the starting values: a rotated tablet does not
  // close the files that are being read.
  const [wrap, setWrap] = useState(!wide);
  const [open, setOpen] = useState(() => initialOpen(files, wide));
  const [shownFiles, setShownFiles] = useState(files);
  if (shownFiles !== files) {
    setShownFiles(files);
    setOpen(initialOpen(files, wide));
  }

  const setFileOpen = useCallback((index: number, next: boolean) => {
    // A <details> also reports a change made by the state itself.
    setOpen((current) => (current[index] === next ? current : current.map((value, i) => (i === index ? next : value))));
  }, []);

  if (files.length === 0) {
    return <div className="diff-text"><CodeText value={diff} as="pre" /></div>;
  }

  const allExpanded = open.every(Boolean);

  // The location hash holds the console state, so a jump scrolls and moves
  // focus itself instead of following the anchor.
  function jumpToFile(event: MouseEvent, index: number) {
    event.preventDefault();
    flushSync(() => setFileOpen(index, true));
    const target = document.getElementById(`diff-file-${index}`);
    target?.scrollIntoView?.();
    target?.querySelector("summary")?.focus({ preventScroll: true });
  }

  const jumpList = (
    <ul className="diff-jump__list">
      {files.map((file, index) => (
        <li key={index}>
          <a href={`#diff-file-${index}`} onClick={(event) => jumpToFile(event, index)}><CodeText value={file.path} /></a>
        </li>
      ))}
    </ul>
  );

  return (
    <div className="diff-view">
      <div className="diff-toolbar">
        <span className="diff-toolbar__totals">
          <span>{t("detail.diff.fileCount", { count: files.length })}</span>
          <Counts additions={files.reduce((sum, file) => sum + file.additions, 0)} deletions={files.reduce((sum, file) => sum + file.deletions, 0)} />
        </span>
        <label className="diff-toolbar__wrap">
          <input type="checkbox" checked={wrap} onChange={(event) => setWrap(event.currentTarget.checked)} />
          {t("detail.diff.wrap")}
        </label>
        <Button onClick={() => setOpen(files.map(() => !allExpanded))}>
          {allExpanded ? t("detail.diff.collapseAll") : t("detail.diff.expandAll")}
        </Button>
      </div>
      {files.length > 1 && (
        <nav className="diff-jump" aria-label={t("detail.diff.jumpToFile")}>
          {files.length > MANY_FILES ? (
            <details>
              <summary><Icon name="chevron" />{t("detail.diff.jumpToFile")}</summary>
              {jumpList}
            </details>
          ) : jumpList}
        </nav>
      )}
      {files.map((file, index) => (
        <FileChanges key={index} index={index} file={file} open={open[index] ?? false} wrap={wrap} onToggle={setFileOpen} />
      ))}
    </div>
  );
}

function Counts({ additions, deletions }: { additions: number; deletions: number }) {
  const { t, format } = useI18n();
  const params = { additions: format.number(additions), deletions: format.number(deletions) };
  return (
    <span className="diff-counts" role="img" aria-label={t("detail.diff.fileSummary", params)}>
      <span className="diff-count-add">+{params.additions}</span>
      <span className="diff-count-del">-{params.deletions}</span>
    </span>
  );
}

interface FileChangesProps {
  index: number;
  file: DiffFile;
  open: boolean;
  wrap: boolean;
  onToggle(index: number, open: boolean): void;
}

// Memoised: opening one file does not render the lines of the others again.
const FileChanges = memo(function FileChanges({ index, file, open, wrap, onToggle }: FileChangesProps) {
  const { t } = useI18n();
  return (
    <details id={`diff-file-${index}`} className="diff-file" open={open} onToggle={(event) => onToggle(index, event.currentTarget.open)}>
      <summary className="diff-file__summary">
        <Icon name="chevron" />
        <CodeText value={file.path} />
        <Counts additions={file.additions} deletions={file.deletions} />
      </summary>
      {/* A closed file has no lines in the document: a large diff stays small. */}
      {open && (wrap ? (
        <div className="diff-lines diff-lines--wrap" dir="ltr" translate="no"><Lines file={file} /></div>
      ) : (
        <ScrollRegion axis="x" label={t("detail.diff.region", { path: file.path })} className="diff-lines"><Lines file={file} /></ScrollRegion>
      ))}
    </details>
  );
});

function Lines({ file }: { file: DiffFile }) {
  return file.lines.map((line, index) => (
    <span key={index} className={`diff-line diff-${line.kind}`} dir="ltr" translate="no">
      {/* CodeText marks hidden direction controls; ASCII text has none. */}
      {/[^\x00-\x7f]/.test(line.text) ? <CodeText value={line.text} /> : line.text || " "}
    </span>
  ));
}
