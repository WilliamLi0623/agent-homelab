import { useMemo } from "react";
import { useI18n } from "../i18n/context";
import { parseUnifiedDiff } from "./diff";

const COLLAPSE_THRESHOLD = 400;

export default function DiffView({ diff }: { diff: string }) {
  const { t, format } = useI18n();
  const files = useMemo(() => parseUnifiedDiff(diff), [diff]);

  if (files.length === 0) {
    return <pre className="diff-preview">{diff}</pre>;
  }

  return (
    <div className="diff-view">
      <div className="diff-view-header muted-label">{t("detail.diff.fileCount", { count: files.length })}</div>
      {files.map((file, index) => (
        <details key={`${file.path}-${index}`} className="diff-file" open={file.lines.length <= COLLAPSE_THRESHOLD}>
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
      ))}
    </div>
  );
}
