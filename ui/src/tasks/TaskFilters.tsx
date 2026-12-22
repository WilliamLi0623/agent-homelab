import type { JSX, KeyboardEvent, RefObject } from "react";
import { useI18n } from "../i18n/context";
import { Button } from "../ui/Button";
import { Field } from "../ui/Field";
import { Icon } from "../ui/Icon";

interface TaskFiltersProps {
  query: string;
  repo: string;
  repositories: string[];
  // Only a phone has the disclosure; the stylesheet shows the fields on every
  // wider page whatever this says.
  collapsed: boolean;
  onCollapsed(collapsed: boolean): void;
  onChange(next: { query: string; repo: string }): void;
  searchRef: RefObject<HTMLInputElement | null>;
}

export function TaskFilters({ query, repo, repositories, collapsed, onCollapsed, onChange, searchRef }: TaskFiltersProps): JSX.Element {
  const { t } = useI18n();
  const active = (repo ? 1 : 0) + (query.trim() ? 1 : 0);

  // Escape clears, then leaves. While an input method composes it belongs to
  // the input method.
  function handleKeyDown(event: KeyboardEvent<HTMLInputElement>) {
    if (event.key !== "Escape" || event.nativeEvent.isComposing || event.keyCode === 229) return;
    event.preventDefault();
    if (query) onChange({ query: "", repo });
    else event.currentTarget.blur();
  }

  return (
    <div className="filters" role="search" aria-label={t("console.filter.label")}>
      <Button className="filters__toggle" aria-expanded={!collapsed} aria-controls="task-filter-fields" onClick={() => onCollapsed(!collapsed)}>
        {active > 0 ? t("console.filter.on", { count: active }) : t("console.filter.open")}
        <Icon name="chevron" />
      </Button>
      <div id="task-filter-fields" className="filters__fields" data-collapsed={collapsed || undefined}>
        <Field id="filter-repository" label={t("console.filter.repository")}>
          {(field) => (
            <select {...field} value={repo} onChange={(event) => onChange({ query, repo: event.target.value })}>
              <option value="">{t("console.filter.allRepositories")}</option>
              {repo && !repositories.includes(repo) && <option value={repo}>{t("console.filter.repositoryMissing", { repository: repo })}</option>}
              {repositories.map((name) => <option key={name} value={name}>{name}</option>)}
            </select>
          )}
        </Field>
        <Field id="filter-search" label={t("console.filter.search")}>
          {(field) => <input {...field} ref={searchRef} type="search" value={query} onChange={(event) => onChange({ query: event.target.value, repo })} onKeyDown={handleKeyDown} placeholder={t("console.filter.searchPlaceholder")} />}
        </Field>
      </div>
    </div>
  );
}
