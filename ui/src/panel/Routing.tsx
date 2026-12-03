import { useEffect, useState } from "preact/hooks";
import { t } from "../i18n";
import { Toggle } from "../popup/Toggle";
import { store, type Failure, type Snapshot } from "../store";
import type { DevTarget, SubscriptionInfo } from "../types";
import { subName } from "./RemoveDialog";

const PRESETS = ["all-proxy", "all-except-ru", "selected-only"] as const;

type Choice = "provider" | "happ" | (typeof PRESETS)[number];

function choiceOf(sub: SubscriptionInfo): Choice {
  const r = sub.routing;
  if (r.kind === "preset") return (PRESETS as readonly string[]).includes(r.preset ?? "") ? (r.preset as Choice) : "all-proxy";
  return r.kind;
}

/** Add or replace the Happ routing profile of one subscription: a happ:// link or a file, one import request. */
function HappImport({ sub, snap }: { sub: SubscriptionInfo; snap: Snapshot }) {
  const [text, setText] = useState("");
  const [error, setError] = useState<Failure | undefined>();
  const busy = !!snap.busy[`happ:${sub.id}`];
  const send = async () => {
    if (busy || !text.trim()) return;
    setError(undefined);
    const r = await store.importHappRouting(sub.id, text);
    if (r === "skipped") return;
    if (r !== "done") setError(r);
    else setText("");
  };
  return (
    <div class="happ-import">
      <label for={`happ-text-${sub.id}`}>{t("routing.happ.label")}</label>
      <div class="inline">
        <input
          id={`happ-text-${sub.id}`}
          type="text"
          spellcheck={false}
          autocomplete="off"
          value={text}
          onInput={(e) => setText((e.target as HTMLInputElement).value)}
        />
        <button class="button" disabled={busy || !text.trim()} onClick={() => void send()}>
          {t("routing.happ.submit")}
        </button>
      </div>
      <button
        class="link"
        onClick={() =>
          void store.pickFile().then((v) => {
            if (v !== undefined) setText(v.replace(/^﻿/, ""));
          })
        }
      >
        {t("routing.happ.file")}
      </button>
      {error && (
        <div class="failure" role="alert">
          <div>{error.text}</div>
          <div class="muted">{error.hint}</div>
        </div>
      )}
    </div>
  );
}

function SourceCard({ sub, snap }: { sub: SubscriptionInfo; snap: Snapshot }) {
  const chosen = choiceOf(sub);
  const busy = !!snap.busy[`routing:${sub.id}`];
  const pending = snap.routingPending.includes(sub.id);
  const st = snap.state;
  const activeSub = snap.profiles.find((p) => p.id === st?.profile)?.subscription === sub.id;
  const live = st?.phase === "connected" || st?.phase === "connecting";
  const reconnecting = !!snap.busy.reconnect;

  const pick = (c: Choice) => {
    if (c === chosen) return;
    void store.setRouting(sub.id, c === "provider" || c === "happ" ? { kind: c } : { kind: "preset", preset: c });
  };
  const option = (c: Choice, label: string, disabled = false) => (
    <label class="radio" key={c}>
      <input type="radio" name={`routing-${sub.id}`} checked={chosen === c} disabled={disabled} onChange={() => pick(c)} />
      <span>{label}</span>
    </label>
  );

  return (
    <section class="group" data-sub={sub.id}>
      <h2>{t("ov.sub.title", { name: subName(sub) })}</h2>
      <fieldset class="field-group" disabled={busy}>
        <legend>{t("routing.source")}</legend>
        {sub.hasProviderRouting && option("provider", t("routing.provider"))}
        {PRESETS.map((p) => option(p, t(`routing.preset.${p}`)))}
        {option("happ", t("routing.happ"), !sub.hasHappRouting)}
      </fieldset>
      <p class="muted">{sub.hasHappRouting ? t("routing.happ.done") : t("routing.happ.none")}</p>
      <details class="happ-details">
        <summary>{sub.hasHappRouting ? t("routing.happ.replace") : t("routing.happ.add")}</summary>
        <HappImport sub={sub} snap={snap} />
      </details>
      {pending && (
        <div class="note routing-next" role="status">
          <span>{t("routing.next")}</span>
          {activeSub && live && (
            <button class="button" disabled={reconnecting} onClick={() => void store.reconnect()}>
              {reconnecting ? t("routing.reconnecting") : t("routing.reconnect")}
            </button>
          )}
        </div>
      )}
    </section>
  );
}

const TARGET_ORDER = ["pwsh5", "pwsh7", "bash", "claude", "vscode", "codex", "gemini"];

function targetLabel(name: string): string {
  return TARGET_ORDER.includes(name) ? t(`dev.target.${name}`) : name;
}

function DevTools({ snap }: { snap: Snapshot }) {
  const on = !!snap.settings?.devTools;
  const connected = snap.state?.phase === "connected";
  useEffect(() => {
    void store.loadDevTargets();
  }, [on, snap.settings === undefined]);
  const targets: DevTarget[] = on ? snap.devTargets ?? [] : [];
  const codexRespects = targets.some((x) => x.name === "codex" && x.note?.includes("respect_system_proxy"));
  return (
    <section class="group" id="devtools">
      <div class="device">
        <div class="device-text">
          <h2>{t("dev.title")}</h2>
          <p class="muted">{t("dev.text")}</p>
        </div>
        <Toggle id="devtools-toggle" on={on} disabled={!snap.settings} label={t("dev.title")} onClick={() => void store.setDevTools(!on)} />
      </div>
      {on && !connected && (
        <div class="note" id="devtools-note" role="note">
          {t("dev.failClosed")}
        </div>
      )}
      <div class="field-group">
        <div class="row-title">{t("dev.targets")}</div>
        {on && targets.length > 0 ? (
          <ul class="targets" id="devtools-targets">
            {targets.map((x) => (
              <li key={x.name} data-target={x.name} data-state={x.state}>
                <span>{targetLabel(x.name)}</span>
                <span class={`target-state target-${x.state}`}>{t(`dev.state.${x.state}`)}</span>
              </li>
            ))}
          </ul>
        ) : (
          <p class="muted">{t("dev.targets.off")}</p>
        )}
      </div>
      <p class="muted" id="devtools-restricted">
        {t("dev.restricted")}
      </p>
      <p class="muted" id="devtools-codex">
        {t("dev.codex")}
      </p>
      {codexRespects && (
        <div class="note" id="devtools-codex-found" role="note">
          {t("dev.codex.found")}
        </div>
      )}
    </section>
  );
}

/** Routing: the rules source per subscription, and developer tools. */
export function Routing({ snap }: { snap: Snapshot }) {
  const subs = [...snap.subscriptions].sort((a, b) => Number(a.manual) - Number(b.manual));
  return (
    <>
      <div class="page-head">
        <h1>{t("nav.routing")}</h1>
      </div>
      <p class="muted">{t("routing.sub")}</p>
      {subs.length === 0 ? <p class="muted">{t("routing.empty")}</p> : subs.map((s) => <SourceCard key={s.id} sub={s} snap={snap} />)}
      <DevTools snap={snap} />
    </>
  );
}
