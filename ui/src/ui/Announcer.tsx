import { createContext, useCallback, useContext, useEffect, useRef, useState, type JSX, type ReactNode } from "react";
import { useI18n } from "../i18n/context";
import type { Message } from "../i18n/types";

type Urgency = "polite" | "assertive";
type Announce = (message: Message, urgency?: Urgency) => void;

const REPEAT_MS = 5_000;

// Without a provider (isolated component tests) nothing is announced.
const AnnouncerContext = createContext<Announce>(() => undefined);

export function useAnnounce(): Announce {
  return useContext(AnnouncerContext);
}

interface Spoken { text: string; id: number }

// Two hidden live nodes without a role, so getByRole("alert") finds only real
// notices. The text is fixed when it is announced: a language change must not
// speak an old message again.
export function AnnouncerProvider({ children }: { children: ReactNode }): JSX.Element {
  const { t } = useI18n();
  const translate = useRef(t);
  useEffect(() => { translate.current = t; }, [t]);
  const [spoken, setSpoken] = useState<Partial<Record<Urgency, Spoken>>>({});
  const last = useRef<{ text: string; at: number } | undefined>(undefined);
  const counter = useRef(0);

  const announce = useCallback<Announce>((message, urgency = "polite") => {
    const text = translate.current.message(message);
    const now = Date.now();
    if (last.current && last.current.text === text && now - last.current.at < REPEAT_MS) return;
    last.current = { text, at: now };
    counter.current += 1;
    // The new message replaces the previous one in both nodes. The key makes a
    // repeated text a new node, which is what a screen reader reacts to.
    setSpoken({ [urgency]: { text, id: counter.current } });
  }, []);

  return (
    <AnnouncerContext.Provider value={announce}>
      {children}
      {(["polite", "assertive"] as const).map((urgency) => (
        <div key={urgency} className="visually-hidden" aria-live={urgency} data-announcer={urgency}>
          {spoken[urgency] && <span key={spoken[urgency].id}>{spoken[urgency].text}</span>}
        </div>
      ))}
    </AnnouncerContext.Provider>
  );
}
