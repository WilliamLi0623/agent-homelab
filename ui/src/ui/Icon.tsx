import type { JSX } from "react";
import type { StateTone } from "../components/labels";

export type IconName = "check" | "cross" | "triangle" | "half" | "question" | "empty" | "slash" | "back" | "chevron";

// 16 px outlines in currentColor. Always decorative: the text beside an icon
// carries the meaning.
const shapes: Readonly<Record<IconName, JSX.Element>> = {
  check: <><circle cx="8" cy="8" r="6.25" /><path d="M5.2 8.2l2 2 3.6-4.2" /></>,
  cross: <><circle cx="8" cy="8" r="6.25" /><path d="M5.8 5.8l4.4 4.4M10.2 5.8l-4.4 4.4" /></>,
  triangle: <><path d="M8 2.2L14.4 13.4H1.6z" /><path d="M8 6.4v3.2M8 11.4v.2" /></>,
  half: <><circle cx="8" cy="8" r="6.25" /><path d="M8 1.75a6.25 6.25 0 0 1 0 12.5z" fill="currentColor" /></>,
  question: <><circle cx="8" cy="8" r="6.25" strokeDasharray="2.4 1.6" /><path d="M6.2 6.4a1.8 1.8 0 1 1 2.6 1.6c-.6.3-.8.6-.8 1.2M8 11.2v.2" /></>,
  empty: <circle cx="8" cy="8" r="6.25" />,
  slash: <><circle cx="8" cy="8" r="6.25" /><path d="M3.8 12.2l8.4-8.4" /></>,
  back: <path d="M10 3L5 8l5 5" />,
  chevron: <path d="M6 3l5 5-5 5" />,
};

export function Icon({ name }: { name: IconName }): JSX.Element {
  return (
    <svg className="icon" data-icon={name} width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" focusable="false">
      {shapes[name]}
    </svg>
  );
}

const toneIcons: Readonly<Record<StateTone, IconName>> = {
  success: "check",
  danger: "cross",
  warning: "triangle",
  active: "half",
  unknown: "question",
  pending: "empty",
};

export function ToneIcon({ tone }: { tone: StateTone }): JSX.Element {
  return <Icon name={toneIcons[tone]} />;
}
