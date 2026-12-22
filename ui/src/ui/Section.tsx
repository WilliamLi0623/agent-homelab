import type { JSX, ReactNode, SyntheticEvent } from "react";
import { Icon } from "./Icon";

interface SectionProps {
  id: string;
  title: string;
  level: 2 | 3;
  // Short facts beside the heading: a count, totals, a state chip.
  summary?: ReactNode;
  open: boolean;
  onToggle(open: boolean): void;
  children: ReactNode;
}

export function Section({ id, title, level, summary, open, onToggle, children }: SectionProps): JSX.Element {
  const Heading = level === 2 ? "h2" : "h3";
  // React lets the toggle event of a nested <details> bubble, and browsers
  // fire one for a <details> that is inserted open: neither is a user's toggle
  // of this section.
  function handleToggle(event: SyntheticEvent<HTMLDetailsElement>) {
    if (event.target !== event.currentTarget || event.currentTarget.open === open) return;
    onToggle(event.currentTarget.open);
  }
  return (
    <details id={id} className="section" open={open} onToggle={handleToggle}>
      <summary className="section__summary">
        <Icon name="chevron" />
        <Heading className="section__title">{title}</Heading>
        {summary !== undefined && <span className="section__meta">{summary}</span>}
      </summary>
      <div className="section__body">{children}</div>
    </details>
  );
}
