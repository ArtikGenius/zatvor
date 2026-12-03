import { countryName } from "../format";
import { errorText, getLang, t } from "../i18n";
import type { Snapshot } from "../store";
import { Iris, toneOf } from "./Iris";

const STATE_LABEL = {
  connected: "state.connected",
  connecting: "state.connecting",
  disconnected: "state.disconnected",
  degraded: "state.degraded",
  failed: "state.error",
} as const;

/** The iris and the state: label, then the exit address or the human text. */
export function Hero({ snap }: { snap: Snapshot }) {
  const st = snap.state;
  if (!st) return null;
  const tone = toneOf(st.phase);
  const lang = getLang();
  const ip = st.check.ipv4 || st.check.ipv6 || "";
  const country = st.country ?? "";
  const fault = st.phase === "failed" || st.phase === "degraded";
  const err = errorText(st.error?.code);

  return (
    <section class={`hero hero-${tone}`} aria-live="polite">
      <Iris tone={tone} code={st.phase === "connected" ? country : ""} />
      <div class="hero-text">
        <div class="state-line" id="state-line">
          <span class="dot" />
          {t(STATE_LABEL[st.phase])}
        </div>
        {st.phase === "connected" ? (
          <>
            <div class="exit-ip" id="exit-ip">
              {ip || t("exit.none")}
            </div>
            <div class="muted" id="exit-country">
              {countryName(country, lang)}
            </div>
            <div class="muted">
              {st.check.ipv4 && st.check.ipv6 ? t("exit.ipv6", { ip: st.check.ipv6 }) : t("state.connected.text")}
            </div>
          </>
        ) : fault ? (
          <>
            <div class="headline" id="error-text">
              {st.error ? err.text : t("state.degraded.text")}
            </div>
            {st.error && <div class="muted" id="error-hint">{err.hint}</div>}
          </>
        ) : (
          <div class="headline muted-headline">{t(st.phase === "connecting" ? "state.connecting.text" : "state.disconnected.text")}</div>
        )}
      </div>
    </section>
  );
}
