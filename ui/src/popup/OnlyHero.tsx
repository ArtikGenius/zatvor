import { countryName } from "../format";
import { getLang, t } from "../i18n";
import { formatAgo } from "../protection";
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
  const tone = ok ? "ok" : bad ? "bad" : "busy";
  const paused = !!prot.pausedUntil;
  const label = paused ? "state.protected.paused" : ok ? "state.protected" : bad ? "state.error" : "state.connecting";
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
          <div class="headline muted-headline">{t("protect.only.checking")}</div>
        )}
      </div>
    </section>
  );
}
