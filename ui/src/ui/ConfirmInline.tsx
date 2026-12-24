import { useId, useLayoutEffect, useRef, type JSX, type KeyboardEvent } from "react";
import { Button } from "./Button";

interface ConfirmInlineProps {
  question: string;
  consequence: string;
  confirm: string;
  keep: string;
  busy?: boolean;
  onConfirm(): void;
  onClose(): void;
}

// The second step of a consequential action, in place. Focus starts on the
// safe button and returns to the element that had it before. The opener must
// therefore stay mounted while the panel is open.
export function ConfirmInline({ question, consequence, confirm, keep, busy, onConfirm, onClose }: ConfirmInlineProps): JSX.Element {
  const questionID = useId();
  const consequenceID = useId();
  const panel = useRef<HTMLDivElement>(null);
  const safeButton = useRef<HTMLButtonElement>(null);

  useLayoutEffect(() => {
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : undefined;
    const node = panel.current;
    safeButton.current?.focus();
    return () => {
      // Focus that is already elsewhere (a result notice) stays there.
      if (opener?.isConnected && (node?.contains(document.activeElement) || document.activeElement === document.body)) opener.focus();
    };
  }, []);

  function handleKeyDown(event: KeyboardEvent) {
    if (event.nativeEvent.isComposing || event.keyCode === 229) return;
    // The key that opened the panel may still be held down.
    if (event.repeat && (event.key === "Enter" || event.key === " ")) event.preventDefault();
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      if (!busy) onClose();
    }
  }

  return (
    <div ref={panel} className="confirm" role="group" aria-labelledby={questionID} aria-describedby={consequenceID} onKeyDown={handleKeyDown}>
      <strong className="confirm__question" id={questionID}>{question}</strong>
      <p className="confirm__consequence" id={consequenceID}>{consequence}</p>
      <div className="confirm__actions">
        <Button ref={safeButton} busy={busy} onClick={onClose}>{keep}</Button>
        <Button variant="danger" className="btn--solid" busy={busy} onClick={onConfirm}>{confirm}</Button>
      </div>
    </div>
  );
}
