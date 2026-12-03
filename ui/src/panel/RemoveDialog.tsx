import { t } from "../i18n";
import { store, type Snapshot } from "../store";
import type { SubscriptionInfo } from "../types";
import { Modal } from "./Modal";

export function subName(sub: SubscriptionInfo): string {
  return sub.manual ? t("prof.manual") : sub.title || sub.host;
}

/** Asks before a subscription goes, naming it. The Cancel button has the focus. */
export function RemoveDialog({ sub, snap, onClose }: { sub?: SubscriptionInfo; snap: Snapshot; onClose: () => void }) {
  const busy = !!sub && !!snap.busy[`remove:${sub.id}`];
  const confirm = async () => {
    if (sub && (await store.removeSubscription(sub.id))) onClose();
  };
  return (
    <Modal id="remove-dialog" open={!!sub} labelledBy="remove-title" onClose={onClose}>
      {sub && (
        <>
          <h2 id="remove-title">{sub.manual ? t("remove.manual.title") : t("remove.title", { name: subName(sub) })}</h2>
          <p class="muted">{sub.manual ? t("remove.manual.text") : t("remove.text")}</p>
          <div class="dialog-actions">
            <button class="button" autofocus onClick={onClose}>
              {t("remove.cancel")}
            </button>
            <button class="button button-danger" disabled={busy} onClick={() => void confirm()}>
              {t("remove.ok")}
            </button>
          </div>
        </>
      )}
    </Modal>
  );
}
