import { useId, useRef, type JSX } from "react";
import { CodeText } from "./CodeText";
import { CopyButton } from "./CopyButton";

interface CommandBlockProps {
  label: string;
  command: string;
  // False for a command that must be typed by hand; say why in `note`.
  copy: boolean;
  note?: string;
}

export function CommandBlock({ label, command, copy, note }: CommandBlockProps): JSX.Element {
  const labelID = useId();
  const target = useRef<HTMLElement>(null);
  return (
    <div className="command" role="group" aria-labelledby={labelID}>
      <span className="command__label" id={labelID}>{label}</span>
      <div className="command__row">
        <CodeText value={command} ref={target} />
        {copy && <CopyButton value={command} label={label} targetRef={target} />}
      </div>
      {note && <p className="command__note">{note}</p>}
    </div>
  );
}
