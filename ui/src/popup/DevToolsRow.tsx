import { t } from "../i18n";
import { store, type Snapshot } from "../store";
import { Toggle } from "./Toggle";

/** Developer tools through the tunnel; with the tunnel down, says what fails (ADR 0013). */
export function DevToolsRow({ snap }: { snap: Snapshot }) {
  const on = !!snap.settings?.devTools;
  const notConnected = snap.state?.phase !== "connected";
  return (
    <section class="row devtools">
      <div class="row-main">
        <div class="row-title">{t("devtools.title")}</div>
        <div class="muted">{t("devtools.text")}</div>
        {on && notConnected && (
          <div class="note" id="devtools-note" role="note">
            {t("devtools.failClosed")}
          </div>
        )}
      </div>
      <Toggle id="devtools-toggle" on={on} disabled={!snap.settings} label={t("devtools.title")} onClick={() => void store.setDevTools(!on)} />
    </section>
  );
}
