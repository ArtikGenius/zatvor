import { formatClock } from "../format";
import { getLang, t } from "../i18n";
import { appRow, cutErrorText, formatCountdown, frozenGroups, onlyCut, reasonHint, reasonText } from "../protection";
import { store, type Snapshot } from "../store";
import { useNow } from "../useNow";
import { Header } from "./Header";
import { ProtectionWarnings, SafeNote } from "./Protection";

/** Circumference of the progress ring (r = 61.5 in the 128 box). */
const RING = 386.4;

/**
 * The popup while a group is frozen: the countdown to the close, why, what is
 * paused, and the three choices. Opens by itself when a group freezes.
 *
 * While every held group is only cut (OnProblem "block": network off, apps
 * open) nothing counts down and nothing is frozen: the popup says the network
 * is cut and offers one button, a polite close.
 */
export function Paused({ snap }: { snap: Snapshot }) {
  const now = useNow(1000);
  const lang = getLang();
  const prot = snap.protection!;
  const groups = frozenGroups(prot);
  const first = groups[0];
  const timed = groups.filter((g) => g.closeAt);
  const next = timed.reduce<string | undefined>((best, g) => (best === undefined || Date.parse(g.closeAt!) < Date.parse(best) ? g.closeAt : best), undefined);
  const unkept = groups.filter((g) => g.closeAt && !g.kept);
  const cut = onlyCut(prot);
  const closing = groups.some((g) => g.closing);
  const cutError = cutErrorText(groups.find((g) => g.cutError)?.cutError);
  const cd = next && !cut ? formatCountdown(next, now, lang) : undefined;
  const total = first.closeAt ? Math.max(1, Date.parse(first.closeAt) - Date.parse(first.since)) : 1;
  const share = next ? Math.min(1, Math.max(0, (Date.parse(next) - now) / total)) : 1;
  const reasonLine = reasonText(first.reason, formatClock(first.since, lang));
  const st = snap.state;
  const profile = snap.profiles.find((p) => p.id === (st?.profile ?? store.activeId()));
  const canReconnect = prot.mode === "tunnel" && !!profile && !snap.busy["protect:close"];

  let connLine: string;
  if (first.reason === "tunnel_down") {
    if (st?.phase === "connecting" || st?.phase === "degraded") connLine = t("protect.frozen.reconnecting", { name: profile?.name ?? "" });
    else connLine = t("protect.frozen.waiting");
  } else {
    connLine = reasonHint(first.reason);
  }

  const apps = groups.flatMap((g) => g.apps);
  return (
    <>
      <Header />
      <main class="body paused" id="paused">
        <section class="hero hero-paused" aria-live="polite">
          <div class="iris iris-paused">
            <svg
              width="112"
              height="112"
              viewBox="0 0 128 128"
              role="img"
              aria-label={cut ? t("protect.cut.ring") : cd ? t("protect.frozen.ring", { n: cd.value, unit: cd.unit }) : t("protect.frozen.ring.kept")}
            >
              <defs>
                <clipPath id="iris-clip">
                  <circle cx="64" cy="64" r="56" />
                </clipPath>
              </defs>
              <circle class="iris-bg" cx="64" cy="64" r="56" />
              <g clip-path="url(#iris-clip)">
                <path class="iris-blades" d="M64.0 8.0L98.1 108.4M112.5 36.0L42.6 115.7M112.5 92.0L8.5 71.3M64.0 120.0L29.9 19.6M15.5 92.0L85.4 12.3M15.5 36.0L119.5 56.7" />
              </g>
              <circle class="iris-ring" cx="64" cy="64" r="56" />
              <circle class="ring-track" cx="64" cy="64" r="61.5" />
              <circle
                class="ring-progress"
                cx="64"
                cy="64"
                r="61.5"
                stroke-dasharray={`${(RING * share).toFixed(1)} ${RING}`}
                transform="rotate(-90 64 64)"
              />
            </svg>
            <div class="iris-count" aria-hidden="true">
              {cd ? (
                <>
                  <span class="count-value" id="countdown">
                    {cd.value}
                  </span>
                  <span class="count-unit">{cd.unit}</span>
                </>
              ) : (
                <span class="count-value">II</span>
              )}
            </div>
          </div>
          <div class="hero-text">
            <div class="state-line">
              <span class="dot" />
              {t(cut ? "protect.cut.label" : "protect.frozen.label")}
            </div>
            <div class="headline-big" id="frozen-reason">
              {cut ? t("protect.cut.headline") : reasonLine}
            </div>
            {cut && reasonLine && (
              <div class="text2" id="cut-reason">
                {reasonLine}
              </div>
            )}
            {connLine && <div class="text2">{connLine}</div>}
            <div class="muted">{cut ? t("protect.cut.text") : t(unkept.length > 0 ? "protect.frozen.willclose" : "protect.frozen.kept")}</div>
            {cutError && (
              <div class="muted" id="cut-error">
                {cutError}
              </div>
            )}
          </div>
        </section>
        <section class="protection">
          {st?.safe && <SafeNote />}
          {apps.map((a, i) => {
            const r = appRow(a);
            return (
              <div class="app-row" key={`${a.id}:${i}`}>
                <span class="app-name">{a.name}</span>
                <span class={`app-state tone-${r.tone}`}>{r.text}</span>
              </div>
            );
          })}
          <div class="muted others">{t("protect.frozen.others")}</div>
          <ProtectionWarnings prot={prot} />
        </section>
        <div class="paused-actions">
          {canReconnect && (
            <button class="big big-primary" id="reconnect" onClick={() => void store.connect(profile!.id)}>
              {t("protect.reconnect")}
            </button>
          )}
          {cut ? (
            <button class="big big-danger" id="close-now" disabled={closing || !!snap.busy["protect:close"]} onClick={() => void store.closeFrozen()}>
              {closing ? t("protect.cut.closing") : t("protect.cut.close")}
            </button>
          ) : (
            <div class="paused-pair">
              <button
                class="big"
                id="keep"
                disabled={unkept.length === 0}
                onClick={() => {
                  for (const g of unkept) void store.keepFrozen(g.id);
                }}
              >
                {t("protect.keep")}
              </button>
              <button class="big big-danger" id="close-now" disabled={!!snap.busy["protect:close"]} onClick={() => void store.closeFrozen()}>
                {t("protect.close")}
              </button>
            </div>
          )}
        </div>
      </main>
    </>
  );
}
