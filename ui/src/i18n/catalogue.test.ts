import { describe, expect, it } from "vitest";
import { en } from "./en";
import { SUPPORTED_LOCALES } from "./locales";
import { catalogues, createFormatters, createTranslator, placeholdersOf } from "./translate";
import type { MessageValue } from "./types";

const sourceKeys = Object.keys(en).sort();
const forms = (value: MessageValue): [string, string][] => typeof value === "string" ? [["text", value]] : Object.entries(value);

describe("message catalogues", () => {
  it.each(SUPPORTED_LOCALES)("%s has exactly the source keys", (locale) => {
    expect(Object.keys(catalogues[locale]).sort()).toEqual(sourceKeys);
  });

  it.each(SUPPORTED_LOCALES)("%s keeps the source shape and placeholders of every message", (locale) => {
    const categories = new Intl.PluralRules(locale).resolvedOptions().pluralCategories;
    for (const key of sourceKeys) {
      const source = en[key as keyof typeof en] as MessageValue;
      const value = catalogues[locale][key as keyof typeof en] as MessageValue;
      const expected = placeholdersOf(typeof source === "string" ? source : source.other);
      expect(typeof value, key).toBe(typeof source);
      if (typeof value !== "string") {
        // Exactly the plural categories the locale uses: one/other for
        // English, other only for Chinese, Japanese and Korean.
        expect(Object.keys(value).sort(), key).toEqual([...categories].sort());
      }
      for (const [form, text] of forms(value)) {
        expect(text.trim(), `${locale} ${key} ${form}`).not.toBe("");
        expect(text, `${locale} ${key} ${form}`).toBe(text.trim());
        expect(placeholdersOf(text), `${locale} ${key} ${form}`).toEqual(expected);
      }
    }
  });

  const cjk = "\\u3040-\\u30ff\\u3400-\\u9fff\\uac00-\\ud7af";
  it.each(["zh-CN", "zh-TW", "ja"] as const)("%s uses full-width punctuation with no space before it", (locale) => {
    for (const [key, value] of Object.entries(catalogues[locale])) {
      for (const [, text] of forms(value)) {
        expect(new RegExp(`[${cjk}][,.;:!?()]`).test(text), `${key}: ${text}`).toBe(false);
        expect(/ [，。：；！？、）]/.test(text), `${key}: ${text}`).toBe(false);
      }
    }
  });

  it.each(["zh-CN", "zh-TW"] as const)("%s separates Han text from Latin words, numbers and placeholders", (locale) => {
    for (const [key, value] of Object.entries(catalogues[locale])) {
      for (const [, text] of forms(value)) {
        expect(/[㐀-鿿][A-Za-z0-9{]|[A-Za-z0-9}][㐀-鿿]/.test(text), `${key}: ${text}`).toBe(false);
      }
    }
  });

  // A guard against machine conversion slips: characters that exist only in
  // one script (common in this UI) must not appear in the other catalogue.
  const simplifiedOnly = "务库设认败试话时间网络载录页们这个发选择请无当运应确将开关过还没为对说该与资讯标块产单击级换输错误权详视图历显实现辑";
  const traditionalOnly = "務庫設認敗試話時間網絡載錄頁們這個發選擇請無當運應確將開關過還沒為對說該與資訊標塊產單擊級換輸錯誤權詳視圖歷顯實現輯";
  function scriptSlips(locale: "zh-CN" | "zh-TW", forbidden: string) {
    const slips: string[] = [];
    for (const [key, value] of Object.entries(catalogues[locale])) {
      for (const [, text] of forms(value)) {
        for (const char of text) if (forbidden.includes(char)) slips.push(`${key}: ${char}`);
      }
    }
    return slips;
  }
  it("keeps Simplified and Traditional characters apart", () => {
    expect(scriptSlips("zh-TW", simplifiedOnly)).toEqual([]);
    expect(scriptSlips("zh-CN", traditionalOnly)).toEqual([]);
  });
});

describe("state labels that must not look alike", () => {
  // In-progress versus done, and a count of all active states versus the
  // one RUNNING badge: each group must render as distinct labels.
  const groups: (keyof typeof en)[][] = [
    ["session.connection.connected", "session.connection.connecting", "session.connection.reconnecting", "session.connection.disconnected"],
    ["console.filter.state.active", "state.task.RUNNING"],
    ["session.entry.sending", "session.entry.complete", "session.entry.unknown"],
    ["state.attempt.STARTING", "state.attempt.RUNNING", "state.attempt.COMPLETED"],
    ["state.continuation.PENDING", "state.continuation.DELIVERED", "state.continuation.REJECTED", "state.continuation.UNKNOWN"],
    ["state.task.QUEUED", "state.task.DISPATCHED", "state.task.RUNNING", "state.task.SUCCEEDED", "state.task.BLOCKED", "state.task.FAILED"],
    ["detail.stream.connecting", "detail.stream.live", "detail.stream.reconnecting", "detail.stream.ended", "detail.stream.failed", "detail.stream.sessionExpired"],
    ["detail.read.live", "detail.read.notLive", "detail.read.final"],
    ["detail.cancel.pendingTitle", "detail.cancel.lostTitle"],
    ["detail.continuation.delivered", "detail.continuation.pending", "detail.continuation.rejected", "detail.continuationUnknown"],
  ];
  it.each(SUPPORTED_LOCALES)("%s keeps each group distinct", (locale) => {
    const t = createTranslator(locale);
    for (const group of groups) {
      const labels = group.map((key) => t.message({ key }).replace(/…$/, ""));
      expect(new Set(labels).size, `${locale}: ${labels.join(" / ")}`).toBe(group.length);
    }
  });

  // In a cancel dialog a bare "Cancel" is ambiguous, and in Japanese and Korean
  // dialogs it means "close": the safe button avoids the word, the other one
  // says what is cancelled.
  it.each([["en", "cancel"], ["zh-CN", "取消"], ["zh-TW", "取消"], ["ja", "キャンセル"], ["ko", "취소"]] as const)("%s keeps the two cancel-dialog buttons apart", (locale, word) => {
    const t = createTranslator(locale);
    for (const key of ["detail.cancel.keep", "detail.cancel.keepCold"] as const) expect(t(key).toLowerCase(), key).not.toContain(word);
    for (const label of [t("detail.cancel.confirm", { number: 2 }), t("detail.cancel.confirmCold")]) {
      expect(label.toLowerCase()).toContain(word);
      expect(label.length).toBeGreaterThan(word.length + 1);
    }
  });

  it("never says the Controller schedules: Hermes Kanban schedules, the Controller executes", () => {
    for (const [key, value] of Object.entries(en)) {
      for (const [, text] of forms(value as MessageValue)) {
        if (/schedul/i.test(text)) expect(text, key).toMatch(/Hermes Kanban schedules/);
        expect(text, key).not.toMatch(/Controller (owns|handles|decides|schedules)/);
      }
    }
  });

  it("uses the agreed Japanese connection labels", () => {
    const t = createTranslator("ja");
    expect(t("session.connection.connected")).toBe("接続済み");
    expect(t("session.connection.connecting")).toBe("接続中…");
  });
});

describe("translator", () => {
  it("interpolates named placeholders and formats numbers for the locale", () => {
    expect(createTranslator("en")("detail.attemptNumber", { number: 1234 })).toBe("Attempt 1,234");
    expect(createTranslator("en")("detail.historicalProfile", { profile: "worker" })).toBe("Historical profile: worker");
    expect(createTranslator("ja")("detail.attemptNumber", { number: 2 })).toBe("試行 2");
  });

  it("selects plural forms through Intl.PluralRules", () => {
    const t = createTranslator("en");
    expect(t("detail.messageCount", { count: 1 })).toBe("1 message");
    expect(t("detail.messageCount", { count: 0 })).toBe("0 messages");
    expect(t("detail.messageCount", { count: 2 })).toBe("2 messages");
    expect(createTranslator("zh-CN")("detail.messageCount", { count: 1 })).toBe("1 条消息");
    expect(createTranslator("ko")("detail.messageCount", { count: 1 })).toBe("메시지 1개");
  });
});

describe("locale-aware formatting", () => {
  const instant = "2026-12-11T09:30:00Z";
  it.each(SUPPORTED_LOCALES)("%s formats dates, numbers and relative times with Intl", (locale) => {
    const format = createFormatters(locale);
    expect(format.dateTime(instant)).toBe(new Intl.DateTimeFormat(locale, { dateStyle: "medium", timeStyle: "medium" }).format(new Date(instant)));
    expect(format.number(12345)).toBe(new Intl.NumberFormat(locale).format(12345));
    const now = Date.parse(instant);
    expect(format.relativeTime(new Date(now - 5 * 60_000), now)).toBe(new Intl.RelativeTimeFormat(locale, { numeric: "auto" }).format(-5, "minute"));
    expect(format.relativeTime(new Date(now - 3 * 24 * 3600_000), now)).toBe(new Intl.RelativeTimeFormat(locale, { numeric: "auto" }).format(-3, "day"));
  });

  it("shows an unparsable server timestamp as received", () => {
    expect(createFormatters("ja").dateTime("not a date")).toBe("not a date");
    expect(createFormatters("ko").relativeTime("now")).toBe("now");
  });
});
