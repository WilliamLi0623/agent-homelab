import { useId, type ButtonHTMLAttributes, type JSX, type MouseEvent, type Ref } from "react";

export interface ButtonProps extends Omit<ButtonHTMLAttributes<HTMLButtonElement>, "disabled"> {
  variant?: "primary" | "secondary" | "quiet" | "danger";
  block?: boolean;
  // Activation is ignored; the button keeps focus, and its width as long as
  // the caller keeps its text.
  busy?: boolean;
  // A translated reason, shown as text after the button.
  unavailable?: string;
  ref?: Ref<HTMLButtonElement>;
}

// The native `disabled` attribute is never used: it drops focus to <body> and
// hides the reason.
export function Button({ variant = "secondary", block, busy, unavailable, className, type = "button", onClick, children, "aria-describedby": describedBy, ...rest }: ButtonProps): JSX.Element {
  const reasonID = useId();
  const blocked = Boolean(busy) || unavailable !== undefined;

  function handleClick(event: MouseEvent<HTMLButtonElement>) {
    if (blocked) {
      // Also stops the submission that Enter in a text field starts through a
      // click on the submit button.
      event.preventDefault();
      event.stopPropagation();
      return;
    }
    onClick?.(event);
  }

  const classes = ["btn", `btn--${variant}`, block && "btn--block", className].filter(Boolean).join(" ");
  const description = [describedBy, unavailable !== undefined && reasonID].filter(Boolean).join(" ") || undefined;
  return (
    <>
      <button {...rest} type={type} className={classes} aria-disabled={blocked || undefined} aria-busy={busy || undefined} aria-describedby={description} onClick={handleClick}>
        {children}
      </button>
      {unavailable !== undefined && <span id={reasonID} className="btn-reason">{unavailable}</span>}
    </>
  );
}
