import { t } from "../i18n";

/** Safe mode: system changes are recorded, not made. */
export function SafeBadge() {
  return (
    <div class="badge" id="safe-badge" title={t("safe.badge.hint")}>
      {t("safe.badge")}
    </div>
  );
}
