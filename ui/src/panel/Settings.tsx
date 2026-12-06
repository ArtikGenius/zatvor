import type { ComponentChildren } from "preact";
import { useState } from "preact/hooks";
import { t } from "../i18n";
import { SafeBadge } from "../popup/SafeBadge";
import { Toggle } from "../popup/Toggle";
import { EMPTY_PROTECTION, store, type Failure, type Snapshot } from "../store";
import type { OnQuit, ProtectionConfig, Settings as SettingsData } from "../types";
import { FailureBox } from "./Apps";
import { Modal } from "./Modal";

const LEVELS = ["warning", "error", "info", "debug", "none"] as const;

function Row({ title, text, textId, children }: { title: string; text?: string; textId?: string; children?: ComponentChildren }) {
  return (
    <div class="setting">
      <div class="setting-text">
        <div class="row-title">{title}</div>
        {text && (
          <p class="muted" id={textId}>
            {text}
          </p>
        )}
      </div>
      {children}
    </div>
  );
}

function Choice<T extends string>({
  name,
  value,
  options,
  onPick,
}: {
  name: string;
  value: T;
  options: [T, string][];
  onPick: (v: T) => void;
}) {
  return (
    <div class="choices" role="radiogroup" aria-label={name}>
      {options.map(([v, label]) => (
        <label class="radio" key={v}>
          <input type="radio" name={name} checked={value === v} onChange={() => onPick(v)} />
          <span>{label}</span>
        </label>
      ))}
    </div>
  );
}

/** What the choices of "Защита программ" write: the protection configuration with one change. */
type Edit = (cur: ProtectionConfig) => ProtectionConfig;

/** Protection mode, the close timer, failover, and what quitting Zatvor does to paused apps. */
function ProtectionSettings({ snap }: { snap: Snapshot }) {
  const cfg = snap.settings?.protection ?? EMPTY_PROTECTION;
  const [failure, setFailure] = useState<Failure | undefined>();
  const [confirmResume, setConfirmResume] = useState(false);
  // Bumped when a radio the user clicked is not saved, so it shows the saved value again.
  const [reset, setReset] = useState(0);
  const saving = !!snap.busy["protection:save"];
  const save = async (edit: Edit): Promise<boolean> => {
    const f = await store.saveProtection(edit);
    setFailure(f);
    if (f) setReset((n) => n + 1);
    return !f;
  };
  const closeAfter = cfg.closeAfterSec > 0 ? cfg.closeAfterSec : 60;
  const onQuit: OnQuit = cfg.onQuit === "keep" || cfg.onQuit === "resume" ? cfg.onQuit : "close";
  const profiles = snap.profiles.filter((p) => !p.disabled);
  const picked = new Set(cfg.failover.profiles);
  return (
    <>
      <div class="page-head sub-head">
        <h2>{t("set.prot.title")}</h2>
      </div>
      <FailureBox failure={failure} id="prot-failure" />
      <div class="settings-list" id="protection-settings">
        <Row title={t("set.mode")} text={t("set.mode.text")}>
          <Choice
            key={`mode${reset}`}
            name={t("set.mode")}
            value={cfg.mode}
            options={[
              ["tunnel", t("set.mode.tunnel")],
              ["protection-only", t("set.mode.only")],
            ]}
            onPick={(mode) => void save((c) => ({ ...c, mode }))}
          />
        </Row>
        <Row title={t("set.close")} text={t("set.close.text")}>
          <Choice
            key={`close${reset}`}
            name={t("set.close")}
            value={cfg.keepFrozen ? "keep" : "close"}
            options={[
              ["close", t("set.close.after", { n: closeAfter })],
              ["keep", t("set.close.keep")],
            ]}
            onPick={(v) => void save((c) => ({ ...c, keepFrozen: v === "keep", closeAfterSec: c.closeAfterSec > 0 ? c.closeAfterSec : 60 }))}
          />
        </Row>
        <div class="setting setting-wide" id="onquit">
          <div class="setting-text">
            <div class="row-title" id="onquit-title">
              {t("set.onquit")}
            </div>
          </div>
          <Choice
            key={`onquit${reset}`}
            name={t("set.onquit")}
            value={onQuit}
            options={[
              ["close", cfg.keepFrozen ? t("set.onquit.close.keep") : t("set.onquit.close", { n: closeAfter })],
              ["keep", t("set.onquit.keep")],
              ["resume", t("set.onquit.resume")],
            ]}
            onPick={(v) => {
              if (v === "resume") {
                setConfirmResume(true);
                return;
              }
              void save((c) => ({ ...c, onQuit: v }));
            }}
          />
        </div>
        <Row title={t("set.failover")} text={t("set.failover.text")}>
          <Toggle
            id="failover-on"
            on={cfg.failover.enabled}
            label={t("set.failover.on")}
            disabled={saving}
            onClick={() => void save((c) => ({ ...c, failover: { ...c.failover, enabled: !c.failover.enabled } }))}
          />
        </Row>
        {cfg.failover.enabled && (
          <fieldset class="field-group" id="failover-list">
            <legend>{t("set.failover.list")}</legend>
            {profiles.length === 0 ? (
              <p class="muted">{t("set.failover.none")}</p>
            ) : (
              profiles.map((p) => (
                <label class="radio" key={p.id}>
                  <input
                    type="checkbox"
                    checked={picked.has(p.id)}
                    disabled={saving}
                    onChange={() =>
                      void save((c) => {
                        const on = c.failover.profiles.includes(p.id);
                        // The order of the profiles list is the order they are tried in.
                        const next = on ? c.failover.profiles.filter((x) => x !== p.id) : [...c.failover.profiles, p.id];
                        return { ...c, failover: { ...c.failover, profiles: profiles.map((x) => x.id).filter((x) => next.includes(x)) } };
                      })
                    }
                  />
                  <span>{p.name}</span>
                </label>
              ))
            )}
          </fieldset>
        )}
      </div>
      <Modal
        id="onquit-dialog"
        open={confirmResume}
        labelledBy="onquit-dialog-title"
        onClose={() => {
          setConfirmResume(false);
          setReset((n) => n + 1);
        }}
      >
        <h2 id="onquit-dialog-title">{t("set.onquit.title")}</h2>
        <p class="warn-text" id="onquit-warning">
          {t("set.onquit.warn")}
        </p>
        <div class="dialog-actions">
          <button class="button" id="onquit-cancel" autofocus onClick={() => setConfirmResume(false)}>
            {t("set.onquit.cancel")}
          </button>
          <button
            class="button button-danger"
            id="onquit-confirm"
            disabled={saving}
            onClick={() =>
              void save((c) => ({ ...c, onQuit: "resume" })).then((ok) => {
                if (ok) setConfirmResume(false);
              })
            }
          >
            {t("set.onquit.confirm")}
          </button>
        </div>
      </Modal>
    </>
  );
}

/** Settings: language, theme, start with the system, update at start, screen-share mode, app protection, diagnostics, log level. */
export function Settings({ snap }: { snap: Snapshot }) {
  const s = snap.settings;
  const diag = !!snap.busy.diag;
  const flip = (key: "startAtLogin" | "updateOnStart") => void store.saveSettings((cur: SettingsData) => ({ ...cur, [key]: !cur[key] }));
  return (
    <>
      <div class="page-head">
        <h1>{t("nav.settings")}</h1>
      </div>
      {snap.state?.safe && (
        <section class="safe-note" id="safe-note">
          <SafeBadge />
          <p class="muted">{t("set.safe.text")}</p>
        </section>
      )}
      {s && (
        <div class="settings-list">
          <Row title={t("set.lang")}>
            <Choice
              name={t("set.lang")}
              value={s.ui.lang}
              options={[
                ["", t("lang.system")],
                ["ru", t("lang.ru")],
                ["en", t("lang.en")],
              ]}
              onPick={(lang) => void store.setPref({ lang })}
            />
          </Row>
          <Row title={t("set.theme")}>
            <Choice
              name={t("set.theme")}
              value={s.ui.theme}
              options={[
                ["system", t("theme.system")],
                ["light", t("theme.light")],
                ["dark", t("theme.dark")],
              ]}
              onPick={(theme) => void store.setPref({ theme })}
            />
          </Row>
          {snap.autostart === false ? (
            <Row title={t("set.startAtLogin")} text={t("set.startAtLogin.portable")} textId="start-at-login-off" />
          ) : (
            <Row title={t("set.startAtLogin")} text={t("set.startAtLogin.text")}>
              <Toggle id="start-at-login" on={s.startAtLogin} label={t("set.startAtLogin")} onClick={() => flip("startAtLogin")} />
            </Row>
          )}
          <Row title={t("set.updateOnStart")} text={t("set.updateOnStart.text")}>
            <Toggle id="update-on-start" on={s.updateOnStart} label={t("set.updateOnStart")} onClick={() => flip("updateOnStart")} />
          </Row>
          <Row title={t("set.hideip")} text={t("set.hideip.text")}>
            <Toggle
              id="hide-ip"
              on={!!s.ui.hideIP}
              label={t("set.hideip")}
              onClick={() => void store.setPref({ hideIP: !s.ui.hideIP })}
            />
          </Row>
          <Row title={t("set.logLevel")} text={t("set.logLevel.text")}>
            <select
              id="log-level"
              aria-label={t("set.logLevel")}
              value={s.logLevel}
              onChange={(e) => {
                const logLevel = (e.target as HTMLSelectElement).value;
                void store.saveSettings((cur) => ({ ...cur, logLevel }));
              }}
            >
              {LEVELS.map((l) => (
                <option key={l} value={l}>
                  {t(`set.logLevel.${l}`)}
                </option>
              ))}
              {!(LEVELS as readonly string[]).includes(s.logLevel) && <option value={s.logLevel}>{s.logLevel}</option>}
            </select>
          </Row>
          <Row title={t("set.diag")} text={t("set.diag.text")}>
            <button
              id="collect-diag"
              class="button"
              disabled={diag}
              onClick={() =>
                void store.saveDiag().then((path) => {
                  if (path) store.info(t("set.diag.saved", { path }));
                })
              }
            >
              {diag ? t("set.diag.running") : t("set.diag.button")}
            </button>
          </Row>
        </div>
      )}
      {s && <ProtectionSettings snap={snap} />}
    </>
  );
}
