import { useEffect, useState } from "preact/hooks";
import { formatDuration, formatSpeed } from "../format";
import { getLang, t } from "../i18n";
import { store, type Snapshot } from "../store";
import { Toggle } from "./Toggle";

/** Re-renders every half minute so the connected time moves. */
function useNow(): number {
  const [now, setNow] = useState(Date.now());
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 30_000);
    return () => clearInterval(id);
  }, []);
  return now;
}

/** The server in use: name, time and speed, the picker and the tunnel switch. */
export function ProfileCard({ snap }: { snap: Snapshot }) {
  const [open, setOpen] = useState(false);
  const now = useNow();
  const lang = getLang();
  const st = snap.state;
  const usable = snap.profiles.filter((p) => !p.disabled);
  const activeId = store.activeId();
  const active = snap.profiles.find((p) => p.id === activeId);
  const on = st?.phase === "connected" || st?.phase === "connecting";

  let sub = t("profile.notConnected");
  if (st?.phase === "connected" && st.since) {
    sub = formatDuration(now - Date.parse(st.since), lang);
    if (snap.traffic) {
      sub += `, ↓ ${formatSpeed(snap.traffic.down, lang)}, ↑ ${formatSpeed(snap.traffic.up, lang)}`;
    }
  } else if (st?.phase === "connecting") {
    sub = t("state.connecting");
  }

  if (!active) {
    return (
      <section class="card profile-card">
        <div class="profile-main">
          <div class="profile-name">{t("profile.none")}</div>
          <div class="muted">{t("profile.none.hint")}</div>
        </div>
        <Toggle on={false} disabled label={t("tunnel.off")} onClick={() => {}} />
      </section>
    );
  }

  return (
    <section class="card profile-card">
      <div class="profile-main">
        {usable.length > 1 ? (
          <button
            class="profile-pick"
            id="profile-pick"
            aria-haspopup="listbox"
            aria-expanded={open}
            aria-label={`${t("profile.pick")}: ${active.name}`}
            onClick={() => setOpen(!open)}
          >
            <span class="profile-name">{active.name}</span>
            <svg width="12" height="12" viewBox="0 0 12 12" fill="none" stroke="currentColor" stroke-width="1.6" aria-hidden="true">
              <path d="M3 4.5l3 3 3-3" />
            </svg>
          </button>
        ) : (
          <div class="profile-name" id="profile-name">
            {active.name}
          </div>
        )}
        <div class="muted tabular" id="profile-sub">
          {sub}
        </div>
        {open && (
          <ul class="picker" role="listbox" aria-label={t("profile.list")}>
            {usable.map((p) => (
              <li key={p.id} role="option" aria-selected={p.id === activeId}>
                <button
                  onClick={() => {
                    setOpen(false);
                    void store.pick(p.id);
                  }}
                >
                  {p.name}
                </button>
              </li>
            ))}
          </ul>
        )}
      </div>
      <Toggle id="tunnel-toggle" on={on} label={t(on ? "tunnel.on" : "tunnel.off")} onClick={() => void store.toggle()} />
    </section>
  );
}
