import { getLang, t } from "../i18n";
import { formatClock } from "../format";
import { appRow, reasonText, ruleText, warningText } from "../protection";
import { store, type Snapshot } from "../store";
import type { AppView, ProtectionView } from "../types";
import { Toggle } from "./Toggle";

/** "Под защитой: <rule text>" (the rules of the groups, one phrase each). */
function underLine(snap: Snapshot, prot: ProtectionView): string {
  const lang = getLang();
  const rules = new Map(snap.settings?.protection?.groups.map((g) => [g.id, g.rule]));
  const texts: string[] = [];
  for (const g of prot.groups) {
    const r = rules.get(g.id);
    if (!r) continue;
    const text = ruleText(r, lang);
    if (!texts.includes(text)) texts.push(text);
  }
  return texts.length > 0 ? t("protect.under", { rule: texts.join("; ") }) : "";
}

/** Warnings and the give-up marker of the protection view, one line each. */
export function ProtectionWarnings({ prot }: { prot: ProtectionView }) {
  const lines: { key: string; text: string }[] = [];
  if (prot.giveUp) lines.push({ key: "giveup", text: t("protect.giveup", { n: prot.giveUp.apps }) });
  for (const code of prot.warnings) {
    if (code === "giveup" && prot.giveUp) continue;
    const text = warningText(code);
    if (text) lines.push({ key: code, text });
  }
  if (prot.trusted) lines.push({ key: "trusted", text: reasonText("trusted", "") });
  if (lines.length === 0) return null;
  return (
    <div class="prot-warnings">
      {lines.map((l) => (
        <div class="note" role="note" data-warning={l.key} key={l.key}>
          {l.text}
        </div>
      ))}
    </div>
  );
}

function Row({ app, paused }: { app: AppView; paused: boolean }) {
  // During a user pause nothing is checked, so a running app is just unprotected.
  const r = paused && (app.status === "running" || app.status === "bypass") ? { text: t("protect.app.unprotected"), tone: "warn" } : appRow(app);
  if (!paused && app.status === "needs_devtools") {
    // D5: no network until developer-tool routing is on; the switch is that one click.
    return (
      <div class="app-row" data-status="needs_devtools">
        <span class="app-name">{app.name}</span>
        <span class="app-state-block">
          <span class={`app-state tone-${r.tone}`}>{r.text}</span>
          <span class="muted app-hint">{t("protect.app.needs_devtools.hint")}</span>
        </span>
        <Toggle id={`routing-${app.id}`} on={false} label={t("protect.app.needs_devtools.switch")} onClick={() => void store.setDevTools(true)} />
      </div>
    );
  }
  return (
    <div class="app-row">
      <span class="app-name">{app.name}</span>
      <span class={`app-state tone-${r.tone}`}>{r.text}</span>
    </div>
  );
}

/** Safe mode (the portable build): protection only records what it would freeze or close. */
export function SafeNote() {
  return (
    <div class="note" role="note" id="safe-note">
      {t("protect.safe")}
    </div>
  );
}

/** The user pause: the warn card with the time and the button that ends it. */
function PausedCard({ until }: { until: string }) {
  return (
    <section class="card paused-card" id="user-paused" role="status">
      <div class="paused-title">{t("protect.paused.until", { time: formatClock(until, getLang()) })}</div>
      <div class="muted">{t("protect.paused.text")}</div>
      <button class="button button-warn" id="resume" onClick={() => void store.resumeProtection()}>
        {t("protect.resume")}
      </button>
    </section>
  );
}

/** Under the hero: what is protected and each app's state. */
export function Protection({ snap, prot }: { snap: Snapshot; prot: ProtectionView }) {
  const paused = !!prot.pausedUntil;
  const apps = prot.groups.flatMap((g) => g.apps);
  const line = underLine(snap, prot);
  return (
    <section class="protection" id="protection">
      {paused && <PausedCard until={prot.pausedUntil!} />}
      {line && !paused && <div class="muted under">{line}</div>}
      {snap.state?.safe && <SafeNote />}
      {apps.map((a, i) => (
        <Row key={`${a.id}:${i}`} app={a} paused={paused} />
      ))}
      <ProtectionWarnings prot={prot} />
    </section>
  );
}

/** The "only protection" card: another client holds the tunnel. */
export function OnlyCard({ onHelp }: { onHelp: () => void }) {
  return (
    <>
      <section class="card only-card" id="only-card">
        <div class="only-title">{t("protect.only.title")}</div>
        <div class="muted">{t("protect.only.text")}</div>
      </section>
      <button class="help-link" id="only-help" onClick={onHelp}>
        {t("protect.only.help")}
      </button>
    </>
  );
}
