import type { JSX, ReactNode } from "react";

interface FieldProps {
  id: string;
  label: string;
  hint?: string;
  error?: string;
  // Spread the argument on the input, select or textarea.
  children(a: { id: string; "aria-describedby"?: string; "aria-invalid"?: true }): ReactNode;
}

export function Field({ id, label, hint, error, children }: FieldProps): JSX.Element {
  const hintID = `${id}-hint`;
  const errorID = `${id}-error`;
  const description = [error && errorID, hint && hintID].filter(Boolean).join(" ");
  return (
    <div className="field">
      <label className="field__label" htmlFor={id}>{label}</label>
      {children({ id, ...(description ? { "aria-describedby": description } : {}), ...(error ? { "aria-invalid": true as const } : {}) })}
      {error && <p className="field__error" id={errorID}>{error}</p>}
      {hint && <p className="field__hint" id={hintID}>{hint}</p>}
    </div>
  );
}
