import { t } from "../i18n";
import { store, type Snapshot } from "../store";

export function Footer({ snap }: { snap: Snapshot }) {
  const canCheck = snap.state?.phase === "connected" && !snap.checking;
  return (
    <footer class="footer">
      <button id="check" disabled={!canCheck} onClick={() => void store.check()}>
        {t("popup.check")}
      </button>
      <button id="panel" onClick={() => store.openPanel()}>
        {t("popup.panel")}
      </button>
    </footer>
  );
}
