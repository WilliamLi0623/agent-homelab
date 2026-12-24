import { createContext, Fragment, useCallback, useContext, useEffect, useRef, useState, type JSX, type ReactNode } from "react";
import { useI18n } from "../i18n/context";
import type { Message } from "../i18n/types";

type Urgency = "polite" | "assertive";
type Announce = (message: Message, urgency?: Urgency) => void;

const REPEAT_MS = 5_000;
// Messages this close together belong to one moment, and all of them stay.
const KEEP_MS = 1_000;

// Without a provider (isolated component tests) nothing is announced.
const AnnouncerContext = createContext<Announce>(() => undefined);

export function useAnnounce(): Announce {
  return useContext(AnnouncerContext);
}

interface Spoken { text: string; id: number; at: number }

const URGENCIES = ["polite", "assertive"] as const;

// Two hidden live nodes without a role, so getByRole("alert") finds only real
// notices. The text is fixed when it is announced: a language change must not
// speak an old message again.
export function AnnouncerProvider({ children }: { children: ReactNode }): JSX.Element {
  const { t } = useI18n();
  const translate = useRef(t);
  useEffect(() => { translate.current = t; }, [t]);
  const [spoken, setSpoken] = useState<Record<Urgency, Spoken[]>>({ polite: [], assertive: [] });
  const last = useRef<{ text: string; at: number } | undefined>(undefined);
  const counter = useRef(0);

  const announce = useCallback<Announce>((message, urgency = "polite") => {
    const text = translate.current.message(message);
    const now = Date.now();
    if (last.current && last.current.text === text && now - last.current.at < REPEAT_MS) return;
    last.current = { text, at: now };
    counter.current += 1;
    // A new message removes the old ones from both nodes, but not those of the
    // same moment. The id makes a repeated text a new element, which is what a
    // screen reader reacts to.
    const next: Spoken = { text, id: counter.current, at: now };
    setSpoken((present) => {
      const recent = (entries: Spoken[]) => entries.filter(({ at }) => now - at <= KEEP_MS);
      const kept = { polite: recent(present.polite), assertive: recent(present.assertive) };
      return { ...kept, [urgency]: [...kept[urgency], next] };
    });
  }, []);

  return (
    <AnnouncerContext.Provider value={announce}>
      {children}
      {URGENCIES.map((urgency) => (
        <div key={urgency} className="visually-hidden" aria-live={urgency} data-announcer={urgency}>
          {/* The space keeps two texts apart where they are read as one. */}
          {spoken[urgency].map(({ id, text }, index) => <Fragment key={id}>{index > 0 && " "}<span>{text}</span></Fragment>)}
        </div>
      ))}
    </AnnouncerContext.Provider>
  );
}
