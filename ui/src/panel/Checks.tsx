import { buildChecks, helperItem, type CheckItem } from "../checks";
import { formatWhen } from "../format";
import { getLang, t } from "../i18n";
import { protectionOnly } from "../protection";
import { store, type Snapshot } from "../store";
import { useNow } from "../useNow";

/** The tone as a mark: a check, an exclamation, a cross, a question or a dot; the shape says it without colour. */
function Mark({ tone }: { tone: CheckItem["tone"] }) {
  const path = tone === "ok" ? "M5 12.5l4.5 4.5L19 7.5" : tone === "warn" ? "M12 7v6M12 17h.01" : tone === "bad" ? "M7 7l10 10M17 7L7 17" : tone === "unknown" ? "M9.5 9a2.5 2.5 0 1 1 3.5 2.3c-.7.4-1 .9-1 1.7M12 17h.01" : "M12 11v6M12 7h.01";
  return (
    <svg class={`check-mark tone-${tone}`} width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" role="img" aria-label={t(`chk.status.${tone}`)}>
      <path d={path} />
    </svg>
  );
}

/** The checks as rows. `detail` adds the time and the per-service lines (the Проверка screen). */
export function CheckList({ items, detail, now }: { items: CheckItem[]; detail?: boolean; now: number }) {
  const lang = getLang();
  return (
    <ul class="check-list">
      {items.map((c) => (
        <li key={c.id} class="check" id={`check-${c.id}`} data-tone={c.tone}>
          <Mark tone={c.tone} />
          <div class="check-body">
            <div class="check-title">{c.title}</div>
            <div class="muted check-text">{c.text}</div>
            {detail && c.at && <div class="muted check-at">{t("chk.at", { when: formatWhen(c.at, now, lang) })}</div>}
            {detail && c.rows && (
              <ul class="check-rows">
                {c.rows.map((r) => (
                  <li key={r.host + r.text} class="muted">
                    {r.host ? `${r.host}: ${r.text}` : r.text}
                  </li>
                ))}
              </ul>
            )}
          </div>
        </li>
      ))}
    </ul>
  );
}

/** The checks of a snapshot, with the address masking of screen-share mode applied. */
export function snapChecks(snap: Snapshot): CheckItem[] {
  return buildChecks(snap.protection, snap.state, getLang(), !!snap.settings?.ui.hideIP);
}

/** Проверка: every check with its last result and time, and "Проверить сейчас". */
export function Checks({ snap }: { snap: Snapshot }) {
  const now = useNow();
  const items = [...snapChecks(snap), helperItem(snap.helper)];
  return (
    <>
      <div class="page-head">
        <h1>{t("chk.title")}</h1>
        <div class="page-actions">
          <button class="button" id="check-now" disabled={snap.checking || (snap.state?.phase === "disconnected" && !protectionOnly(snap.protection))} onClick={() => void store.check()}>
            {snap.checking ? t("chk.running") : t("chk.now")}
          </button>
        </div>
      </div>
      <p class="muted page-lead">{t("chk.lead")}</p>
      <CheckList items={items} detail now={now} />
    </>
  );
}
