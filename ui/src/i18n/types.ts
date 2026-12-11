import type { en } from "./en";

// A plural message lists the CLDR plural categories its locale uses. English
// needs `one` and `other`; Chinese, Japanese and Korean use `other` only, so a
// translator never has to reproduce English plural logic.
export interface PluralForms {
  readonly zero?: string;
  readonly one?: string;
  readonly two?: string;
  readonly few?: string;
  readonly many?: string;
  readonly other: string;
}

export type MessageValue = string | PluralForms;

type Source = typeof en;

export type MessageKey = keyof Source;

// Every locale must provide exactly the source keys, with the same shape: a
// missing or extra key is a compile error in the catalogue that has it.
export type Catalogue = { readonly [K in MessageKey]: Source[K] extends string ? string : PluralForms };

type Placeholders<S> = S extends `${string}{${infer Name}}${infer Rest}` ? Name | Placeholders<Rest> : never;
type ValuePlaceholders<V> = V extends string ? Placeholders<V> : V extends PluralForms ? Placeholders<V[keyof V] & string> | "count" : never;

export type ParamValue = string | number;
export type Params = Readonly<Record<string, ParamValue>>;
export type ParamsFor<K extends MessageKey> = Readonly<Record<ValuePlaceholders<Source[K]>, ParamValue>>;
export type TranslateArgs<K extends MessageKey> = [ValuePlaceholders<Source[K]>] extends [never] ? [params?: undefined] : [params: ParamsFor<K>];

// A message kept in component state is stored as its key and parameters, so a
// later language change re-renders it in the new language.
export interface Message {
  readonly key: MessageKey;
  readonly params?: Params;
}

export function msg<K extends MessageKey>(key: K, ...args: TranslateArgs<K>): Message {
  return args[0] === undefined ? { key } : { key, params: args[0] as Params };
}
