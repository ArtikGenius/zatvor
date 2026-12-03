import { t } from "../i18n";
import type { Diff } from "../types";

const SHOWN = 8;

/** A warning code from the daemon ("plain_http", "profile_kept_old: <server>") in words. */
export function warningText(w: string): string {
  const [code, ...rest] = w.split(": ");
  const name = rest.join(": ");
  const key = `warn.${code}`;
  return t(t(key) ? key : "warn.unknown", { name });
}

function Names({ title, names }: { title: string; names: string[] }) {
  if (names.length === 0) return null;
  return (
    <div class="diff-part">
      <div class="diff-title">{title}</div>
      <ul>
        {names.slice(0, SHOWN).map((n, i) => (
          <li key={i}>{n}</li>
        ))}
        {names.length > SHOWN && <li class="muted">{t("diff.more", { n: names.length - SHOWN })}</li>}
      </ul>
    </div>
  );
}

/** What an import or an update changed: the names added, removed and changed, and the warnings. */
export function DiffCard({ diff, onClose }: { diff: Diff; onClose: () => void }) {
  const none = !diff.added.length && !diff.removed.length && !diff.changed.length;
  return (
    <section class="card diff" role="status" aria-label={t("diff.title")}>
      <div class="card-head">
        <strong>{t("diff.title")}</strong>
        <button class="link" onClick={onClose}>
          {t("diff.close")}
        </button>
      </div>
      {none && <div class="muted">{t("diff.none")}</div>}
      <Names title={t("diff.added")} names={diff.added} />
      <Names title={t("diff.removed")} names={diff.removed} />
      <Names title={t("diff.changed")} names={diff.changed} />
      {diff.warnings.length > 0 && (
        <ul class="diff-warnings">
          {diff.warnings.map((w, i) => (
            <li key={i}>{warningText(w)}</li>
          ))}
        </ul>
      )}
    </section>
  );
}
