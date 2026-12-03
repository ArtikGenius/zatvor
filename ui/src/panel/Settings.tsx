import type { ComponentChildren } from "preact";
import { t } from "../i18n";
import { SafeBadge } from "../popup/SafeBadge";
import { Toggle } from "../popup/Toggle";
import { store, type Snapshot } from "../store";
import type { Settings as SettingsData } from "../types";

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

/** Settings: language, theme, start with the system, update at start, diagnostics, log level. */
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
    </>
  );
}
