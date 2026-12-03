import { t } from "../i18n";
import { store, type Snapshot } from "../store";
import type { SubscriptionInfo } from "../types";

/** Spec §5.3: the provider may serve full settings only to Happ. One button, never automatic. */
export function HappHint({ sub, snap }: { sub: SubscriptionInfo; snap: Snapshot }) {
  const busy = !!snap.busy[`edit:${sub.id}`] || !!snap.busy[`update:${sub.id}`];
  return (
    <section class="card hint" id={`happ-hint-${sub.id}`} aria-labelledby={`happ-hint-title-${sub.id}`}>
      <strong id={`happ-hint-title-${sub.id}`}>{t("happ.title")}</strong>
      <p>{t("happ.text")}</p>
      <div class="card-actions">
        <button class="button button-primary" disabled={busy || !sub.uaPresets} onClick={() => void store.fetchAsHapp(sub.id)}>
          {t("happ.fetch")}
        </button>
        <button class="button" onClick={() => store.closeHint(sub.id)}>
          {t("happ.later")}
        </button>
      </div>
    </section>
  );
}
