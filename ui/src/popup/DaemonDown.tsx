import { t } from "../i18n";
import { store, type Snapshot } from "../store";

/** Shown when zatvord does not answer: the one place that offers to start it. */
export function DaemonDown({ snap }: { snap: Snapshot }) {
  const starting = snap.daemon === "starting";
  return (
    <section class="down" role="alert">
      <svg width="40" height="40" viewBox="0 0 24 24" class="brand-mark" aria-hidden="true">
        <circle cx="12" cy="12" r="10" />
        <path d="M12.0 2.0L21.2 15.9M20.7 7.0L13.2 21.9M20.7 17.0L4.0 18.0M12.0 22.0L2.8 8.1M3.3 17.0L10.8 2.1M3.3 7.0L20.0 6.0" />
      </svg>
      <h1 class="down-title">{t("down.title")}</h1>
      <p class="muted">{t("down.text")}</p>
      <button class="button button-primary" id="start-daemon" disabled={starting} onClick={() => void store.startDaemon()}>
        {t(starting ? "down.starting" : "down.start")}
      </button>
    </section>
  );
}
