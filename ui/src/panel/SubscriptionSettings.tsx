import { useState } from "preact/hooks";
import { t } from "../i18n";
import { store, type Snapshot } from "../store";
import type { SubscriptionInfo, UaPresets } from "../types";
import { Toggle } from "../popup/Toggle";

type Mode = "zatvor" | "happCompatible" | "happ" | "custom";

/** The default UA of any Zatvor version ("Zatvor/<version> (<os>)"); Edit stored the literal one for "". */
const OLD_DEFAULT = /^Zatvor\/\S+ \([a-z0-9]+\)$/;

/** Which preset the subscription's stored UA is ("" is the default). A preset of an older version is still that preset. */
export function uaMode(sub: SubscriptionInfo, presets?: UaPresets): Mode {
  const ua = sub.ua;
  if (ua === "" || ua === presets?.zatvor || OLD_DEFAULT.test(ua)) return "zatvor";
  if (ua === presets?.happCompatible || ua.includes("; happ-compatible)")) return "happCompatible";
  if (ua === presets?.happ || ua.startsWith("Happ/")) return "happ";
  return "custom";
}

const LABELS: Record<Mode, string> = {
  zatvor: "ua.zatvor",
  happCompatible: "ua.happCompatible",
  happ: "ua.happ",
  custom: "ua.custom",
};

/** One subscription's request settings: the User-Agent preset or a custom one, and whether device data is sent. */
export function SubscriptionSettings({ sub, snap }: { sub: SubscriptionInfo; snap: Snapshot }) {
  const presets = snap.info?.uaPresets;
  const stored = uaMode(sub, presets);
  // "Своя" is picked before it is applied, so the choice lives here until the PATCH.
  const [picked, setPicked] = useState<Mode | undefined>();
  const [custom, setCustom] = useState(stored === "custom" ? sub.ua : "");
  const mode = picked ?? stored;
  const busy = !!snap.busy[`edit:${sub.id}`];

  const choose = (m: Mode) => {
    setPicked(m);
    if (m === "custom") return;
    const ua = m === "zatvor" ? "" : presets?.[m];
    if (ua === undefined || (m === stored && ua === sub.ua)) return;
    void store.editSubscription(sub.id, { ua }).then(() => setPicked(undefined));
  };

  const sentUa = mode === "custom" ? sub.ua : presets?.[mode] ?? "";
  const modes: Mode[] = ["zatvor", "happCompatible", "happ", "custom"];

  return (
    <div class="sub-settings" id={`sub-settings-${sub.id}`}>
      <fieldset class="field-group" disabled={busy}>
        <legend>{t("ua.title")}</legend>
        {modes.map((m) => (
          <label class="radio" key={m}>
            <input
              type="radio"
              name={`ua-${sub.id}`}
              checked={mode === m}
              disabled={(m === "happCompatible" || m === "happ") && !presets}
              onChange={() => choose(m)}
            />
            <span>{t(LABELS[m])}</span>
          </label>
        ))}
        {mode === "custom" && (
          <div class="custom-ua">
            <label for={`ua-text-${sub.id}`}>{t("ua.custom.label")}</label>
            <div class="inline">
              <input
                id={`ua-text-${sub.id}`}
                type="text"
                spellcheck={false}
                maxLength={256}
                value={custom}
                onInput={(e) => setCustom((e.target as HTMLInputElement).value)}
              />
              <button
                class="button"
                disabled={!custom.trim() || custom.trim() === sub.ua}
                onClick={() => void store.editSubscription(sub.id, { ua: custom.trim() }).then(() => setPicked(undefined))}
              >
                {t("ua.apply")}
              </button>
            </div>
          </div>
        )}
        {mode === "happ" && <p class="warn-text">{t("ua.happ.warn")}</p>}
        {sentUa && <p class="muted tabular">{t("ua.sent", { ua: sentUa })}</p>}
        {!presets && <p class="muted">{t("ua.presetsUnknown")}</p>}
      </fieldset>

      <div class="device">
        <div class="device-text">
          <div class="row-title" id={`device-title-${sub.id}`}>
            {t("device.title")}
          </div>
          <p class="muted">{t("device.text")}</p>
        </div>
        <Toggle
          on={sub.sendDevice}
          disabled={busy}
          label={t("device.title")}
          onClick={() => void store.editSubscription(sub.id, { sendDevice: !sub.sendDevice })}
        />
      </div>
    </div>
  );
}
