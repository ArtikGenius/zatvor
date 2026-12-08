import { useEffect, useState } from "preact/hooks";
import { countryName } from "../format";
import { getLang, t } from "../i18n";
import { Toggle } from "../popup/Toggle";
import { ruleText } from "../protection";
import { consequence, countryOptions, isV6, parseAddress, shown } from "../protectionEdit";
import { store, EMPTY_PROTECTION, type Failure, type Snapshot } from "../store";
import type { GroupConfig, ProtectionConfig, ProtectionRule } from "../types";
import { FailureBox } from "./Apps";

/** One add the user asked for, waiting for its consequence to be confirmed. */
interface Pending {
  gid: string;
  kind: "country" | "ipv4" | "ipv6";
  /** What is stored: the country code, or the CIDR. */
  value: string;
  /** What the words show: the code, or the address as typed. */
  shown: string;
}

function ConfirmBox({ group, snap, pending, onYes, onNo }: { group: GroupConfig; snap: Snapshot; pending: Pending; onYes: () => void; onNo: () => void }) {
  const hide = !!snap.settings?.ui.hideIP;
  const tun = snap.protection?.checks.tunnel;
  const text = consequence({
    group,
    catalog: snap.apps ?? [],
    lang: getLang(),
    kind: pending.kind,
    value: pending.shown,
    exit: { country: tun?.country, ip: tun?.value },
    hideIP: hide,
  });
  return (
    <div class="card confirm" role="group" aria-label={t("allowed.sure.title")} data-kind={pending.kind}>
      <div class="row-title">{t("allowed.sure.title")}</div>
      <p class="consequence">{text}</p>
      {pending.kind === "ipv6" && <p class="muted">{t("allowed.ipv6.sure")}</p>}
      <div class="card-actions">
        <button class="button" autofocus onClick={onNo}>
          {t("allowed.sure.cancel")}
        </button>
        <button class="button button-strong" disabled={!!snap.busy["protection:save"]} onClick={onYes}>
          {t(pending.kind === "ipv6" ? "allowed.sure.yes6" : "allowed.sure.yes")}
        </button>
      </div>
    </div>
  );
}

/** A text field with its own add button; the check runs before anything is asked of the daemon. */
function AddressField({ id, label, hint, family, onValid }: { id: string; label: string; hint: string; family: 4 | 6; onValid: (cidr: string, ip: string) => string | undefined }) {
  const [text, setText] = useState("");
  const [error, setError] = useState("");
  const submit = () => {
    const r = parseAddress(text, family);
    if ("error" in r) return setError(r.error);
    const e = onValid(r.cidr, r.ip);
    if (e) return setError(e);
    setError("");
    setText("");
  };
  return (
    <div class="addr-field">
      <label for={id}>{label}</label>
      <div class="inline">
        <input
          id={id}
          type="text"
          spellcheck={false}
          autocomplete="off"
          aria-describedby={`${id}-hint`}
          aria-invalid={error ? "true" : undefined}
          value={text}
          onInput={(e) => {
            setText((e.target as HTMLInputElement).value);
            setError("");
          }}
          onKeyDown={(e) => e.key === "Enter" && submit()}
        />
        <button class="button" id={`${id}-add`} onClick={submit}>
          {t("allowed.add")}
        </button>
      </div>
      <p class="muted" id={`${id}-hint`}>
        {hint}
      </p>
      {error && (
        <p class="warn-text" id={`${id}-error`} role="alert">
          {t(error)}
        </p>
      )}
    </div>
  );
}

function Group({ g, snap, pending, setPending, change }: { g: GroupConfig; snap: Snapshot; pending?: Pending; setPending: (p?: Pending) => void; change: (c: (cfg: ProtectionConfig) => ProtectionConfig) => Promise<boolean> }) {
  const lang = getLang();
  const hide = !!snap.settings?.ui.hideIP;
  const [country, setCountry] = useState("");
  const saving = !!snap.busy["protection:save"];
  const rule = g.rule;
  const v4 = rule.cidrs.filter((c) => !isV6(c));
  const v6 = rule.cidrs.filter(isV6);
  const setRule = (f: (r: ProtectionRule) => ProtectionRule) => change((c) => ({ ...c, groups: c.groups.map((x) => (x.id === g.id ? { ...x, rule: f(x.rule) } : x)) }));
  const mine = pending?.gid === g.id ? pending : undefined;
  const ask = (kind: Pending["kind"], value: string, text: string) => setPending({ gid: g.id, kind, value, shown: text });

  const suggestions = (snap.protection?.suggestions ?? []).filter((s) =>
    s.kind === "country" ? !rule.countries.some((c) => c.toUpperCase() === s.value.toUpperCase()) : !rule.cidrs.includes(`${s.value}/${s.kind === "ipv4" ? 32 : 128}`),
  );
  const confirm = () => {
    if (!mine) return;
    void setRule((r) =>
      mine.kind === "country" ? { ...r, countries: [...r.countries, mine.value] } : { ...r, cidrs: [...r.cidrs, mine.value] },
    ).then((ok) => ok && setPending(undefined));
  };
  const dup = (cidr: string) => (rule.cidrs.includes(cidr) ? "allowed.err.dup" : undefined);

  return (
    <section class="group" id={`allowed-${g.id}`} aria-labelledby={`allowed-title-${g.id}`}>
      <div class="group-head">
        <div class="group-title">
          <h2 id={`allowed-title-${g.id}`}>{g.name}</h2>
          <span class="muted">{ruleText(rule, lang)}</span>
        </div>
      </div>

      <div class="setting">
        <div class="setting-text">
          <div class="row-title">{t("allowed.tunnel")}</div>
          <p class="muted">{t("allowed.tunnel.text")}</p>
        </div>
        <Toggle id={`tunnel-${g.id}`} on={rule.tunnelOnly} disabled={saving} label={`${g.name}: ${t("allowed.tunnel")}`} onClick={() => void setRule((r) => ({ ...r, tunnelOnly: !r.tunnelOnly }))} />
      </div>

      <div class="rule-part" data-part="countries">
        <div class="row-title">{t("allowed.countries")}</div>
        {rule.countries.length === 0 ? (
          <p class="muted">{t("allowed.countries.none")}</p>
        ) : (
          <ul class="chips">
            {rule.countries.map((c) => (
              <li key={c} class="chip">
                <span>{countryName(c, lang) || c.toUpperCase()}</span>
                <button class="link link-danger" disabled={saving} aria-label={t("allowed.remove.one", { value: countryName(c, lang) || c })} onClick={() => void setRule((r) => ({ ...r, countries: r.countries.filter((x) => x !== c) }))}>
                  {t("allowed.remove")}
                </button>
              </li>
            ))}
          </ul>
        )}
        <div class="inline">
          <select id={`country-${g.id}`} aria-label={t("allowed.country.pick")} value={country} onChange={(e) => setCountry((e.target as HTMLSelectElement).value)}>
            <option value="">{t("allowed.country.choose")}</option>
            {countryOptions(lang)
              .filter((o) => !rule.countries.some((c) => c.toUpperCase() === o.code))
              .map((o) => (
                <option key={o.code} value={o.code}>
                  {o.name}
                </option>
              ))}
          </select>
          <button class="button" id={`country-add-${g.id}`} disabled={!country} onClick={() => country && (ask("country", country, country), setCountry(""))}>
            {t("allowed.add")}
          </button>
        </div>
      </div>

      <div class="rule-part" data-part="ipv4">
        <div class="row-title">{t("allowed.addr")}</div>
        {v4.length === 0 ? (
          <p class="muted">{t("allowed.addr.none")}</p>
        ) : (
          <ul class="chips">
            {v4.map((c) => (
              <li key={c} class="chip">
                <span class="tabular">{shown(c, hide)}</span>
                <button class="link link-danger" disabled={saving} aria-label={t("allowed.remove.one", { value: shown(c, hide) })} onClick={() => void setRule((r) => ({ ...r, cidrs: r.cidrs.filter((x) => x !== c) }))}>
                  {t("allowed.remove")}
                </button>
              </li>
            ))}
          </ul>
        )}
        <AddressField id={`addr-${g.id}`} label={t("allowed.addr.label")} hint={t("allowed.addr.hint")} family={4} onValid={(cidr, ip) => dup(cidr) ?? (ask("ipv4", cidr, ip), undefined)} />
      </div>

      <div class="rule-part" data-part="ipv6">
        <div class="row-title">{t("allowed.ipv6")}</div>
        <p class="muted">{t("allowed.ipv6.text")}</p>
        {v6.length > 0 && (
          <ul class="chips">
            {v6.map((c) => (
              <li key={c} class="chip">
                <span class="tabular">{shown(c, hide)}</span>
                <button class="link link-danger" disabled={saving} aria-label={t("allowed.remove.one", { value: shown(c, hide) })} onClick={() => void setRule((r) => ({ ...r, cidrs: r.cidrs.filter((x) => x !== c) }))}>
                  {t("allowed.remove")}
                </button>
              </li>
            ))}
          </ul>
        )}
        <AddressField id={`addr6-${g.id}`} label={t("allowed.ipv6.label")} hint={t("allowed.ipv6.hint")} family={6} onValid={(cidr, ip) => dup(cidr) ?? (ask("ipv6", cidr, ip), undefined)} />
      </div>

      {suggestions.length > 0 && !mine && (
        <div class="rule-part" data-part="suggestions">
          <div class="row-title">{t("allowed.suggest.title")}</div>
          <p class="muted">{t("allowed.suggest.text")}</p>
          <ul class="suggestions">
            {suggestions.map((s) => {
              const text = s.kind === "country" ? countryName(s.value, lang) || s.value : shown(s.value, hide);
              return (
                <li key={`${s.kind}:${s.value}`} class="card suggestion" data-kind={s.kind}>
                  <span>{t(`allowed.suggest.${s.kind}`, { value: text })}</span>
                  <button class="button" onClick={() => ask(s.kind, s.kind === "country" ? s.value : `${s.value}/${s.kind === "ipv4" ? 32 : 128}`, s.kind === "country" ? s.value : s.value)}>
                    {t("allowed.suggest.add")}
                  </button>
                </li>
              );
            })}
          </ul>
        </div>
      )}

      {mine && <ConfirmBox group={g} snap={snap} pending={mine} onYes={confirm} onNo={() => setPending(undefined)} />}
    </section>
  );
}

/** Allowed addresses: per group, where its programs may exit; every add says what it means before it is saved. */
export function Allowed({ snap }: { snap: Snapshot }) {
  const cfg = snap.settings?.protection ?? EMPTY_PROTECTION;
  const [failure, setFailure] = useState<Failure | undefined>();
  const [pending, setPending] = useState<Pending | undefined>();
  useEffect(() => {
    void store.loadApps();
  }, []);
  const change = async (f: (c: ProtectionConfig) => ProtectionConfig) => {
    setFailure(undefined);
    const r = await store.saveProtection(f);
    setFailure(r);
    return !r;
  };
  const canUndo = !!snap.protection?.canUndo;
  return (
    <>
      <div class="page-head">
        <h1>{t("nav.allowed")}</h1>
        {canUndo && (
          <button
            class="button"
            id="undo"
            disabled={!!snap.busy["protect:undo"]}
            onClick={() => {
              setPending(undefined);
              void store.undoProtection();
            }}
          >
            {t("allowed.undo")}
          </button>
        )}
      </div>
      <p class="text2 page-lead">{t("allowed.lead")}</p>
      <FailureBox failure={failure} id="allowed-error" />
      {cfg.groups.length === 0 && <p class="empty text2">{t("allowed.empty")}</p>}
      {cfg.groups.map((g) => (
        <Group key={g.id} g={g} snap={snap} pending={pending} setPending={setPending} change={change} />
      ))}
    </>
  );
}
