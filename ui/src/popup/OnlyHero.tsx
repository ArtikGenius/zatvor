import { countryName } from "../format";
import { getLang, t } from "../i18n";
import { anyProbing, formatAgo } from "../protection";
import { shown } from "../protectionEdit";
import type { ProtectionView } from "../types";
import { useNow } from "../useNow";
import { Iris } from "./Iris";

/** The hero of the protection-only mode: the address as the apps see it, the route check. */
export function OnlyHero({ prot, hideIP }: { prot: ProtectionView; hideIP?: boolean }) {
  const now = useNow(1000);
  const lang = getLang();
  const c = prot.checks.tunnel;
  const ok = c.status === "ok";
  const bad = c.status === "bad";
  const paused = !!prot.pausedUntil;
  // No address and nothing that checks by itself: no protected app runs (the
  // address is checked only for running apps) or the last check got no
  // answer. That is a wait for "Проверить", not an endless "connecting".
  const waiting = !c.value && !ok && !bad && (c.status === "unknown" || !anyProbing(prot));
  const tone = ok ? "ok" : bad ? "bad" : waiting ? "off" : "busy";
  const label = paused ? "state.protected.paused" : ok || waiting ? "state.protected" : bad ? "state.error" : "state.connecting";
  const note = c.status === "unknown" ? "protect.only.unknown" : waiting ? "protect.only.idle" : "protect.only.checking";
  const route = prot.checks.route.find((r) => r.status === "ok");
  const ago = route ? Date.parse(route.at) : NaN;
  return (
    <section class={`hero hero-${tone}${paused ? " hero-paused" : ""}`} aria-live="polite">
      <Iris tone={tone} code={ok ? (c.country ?? "") : ""} />
      <div class="hero-text">
        <div class="state-line" id="state-line">
          <span class="dot" />
          {t(label)}
        </div>
        {c.value ? (
          <>
            <div class="exit-ip" id="exit-ip">
              {shown(c.value, !!hideIP)}
            </div>
            <div class="muted" id="exit-country">
              {countryName(c.country ?? "", lang)}
            </div>
            {route && !Number.isNaN(ago) && (
              <div class="muted" id="route-line">
                {t("protect.route.ok", { host: route.host, ago: formatAgo(now - ago, lang) })}
              </div>
            )}
          </>
        ) : (
          <div class="headline muted-headline" id="only-note">{t(note)}</div>
        )}
      </div>
    </section>
  );
}
