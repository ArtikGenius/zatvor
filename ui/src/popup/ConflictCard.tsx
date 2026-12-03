import { t } from "../i18n";
import { store, type Snapshot } from "../store";
import type { Conflict } from "../types";

/** The foreign proxy or PAC Zatvor did not overwrite, from the error or a warning. */
export function findConflict(snap: Snapshot): Conflict | undefined {
  const st = snap.state;
  if (!st) return undefined;
  return st.error?.conflict ?? st.warnings?.find((w) => w.conflict)?.conflict;
}

export function ConflictCard({ conflict }: { conflict: Conflict }) {
  return (
    <section class="card conflict" id="conflict" role="alertdialog" aria-labelledby="conflict-title">
      <div class="conflict-title" id="conflict-title">
        {t("conflict.title")}
      </div>
      <div class="muted">{t(conflict.pac ? "conflict.pac" : "conflict.proxy")}</div>
      {conflict.conn && <div class="muted">{t("conflict.conn", { name: conflict.conn })}</div>}
      <div class="conflict-buttons">
        <button class="button" id="conflict-keep" onClick={() => void store.resolveConflict(false)}>
          {t("conflict.keep")}
        </button>
        <button class="button button-primary" id="conflict-force" onClick={() => void store.resolveConflict(true)}>
          {t("conflict.force")}
        </button>
      </div>
    </section>
  );
}
