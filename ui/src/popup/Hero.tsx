import { countryName } from "../format";
import { errorText, getLang, t } from "../i18n";
import type { Snapshot } from "../store";
import { checksLine } from "../protection";
import { shown } from "../protectionEdit";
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
  const hide = !!snap.settings?.ui.hideIP;
  const ip = shown(st.check.ipv4 || st.check.ipv6 || "", hide);
  const country = st.country ?? "";
  const fault = st.phase === "failed" || st.phase === "degraded";
  const err = errorText(st.error?.code);
  // App protection on: the label says so (Main.dc.html), and the line under the country is the checks.
  const prot = snap.protection;
  const guarded = st.phase === "connected" && !!prot?.enabled;
  const paused = guarded && !!prot?.pausedUntil;
  const label = paused ? "state.protected.paused" : guarded ? "state.protected" : STATE_LABEL[st.phase];
  const checks = guarded && !paused && prot ? checksLine(prot.checks) : "";

  return (
    <section class={`hero hero-${tone}${paused ? " hero-paused" : ""}`} aria-live="polite">
      <Iris tone={tone} code={st.phase === "connected" ? country : ""} />
      <div class="hero-text">
        <div class="state-line" id="state-line">
          <span class="dot" />
          {t(label)}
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
              {checks || (st.check.ipv4 && st.check.ipv6 ? t("exit.ipv6", { ip: shown(st.check.ipv6, hide) }) : t("state.connected.text"))}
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
