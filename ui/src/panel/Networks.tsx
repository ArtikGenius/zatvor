import { useEffect, useState } from "preact/hooks";
import { t } from "../i18n";
import { warningText } from "../protection";
import { shown } from "../protectionEdit";
import { store, EMPTY_PROTECTION, type Failure, type Snapshot } from "../store";
import { FailureBox } from "./Apps";
import { Modal } from "./Modal";

/** Networks: where protection stands down. Trusting needs a confirmation that says so. */
export function Networks({ snap }: { snap: Snapshot }) {
  const cfg = snap.settings?.protection ?? EMPTY_PROTECTION;
  const hide = !!snap.settings?.ui.hideIP;
  const net = snap.networks;
  const [ask, setAsk] = useState(false);
  const [name, setName] = useState("");
  const [failure, setFailure] = useState<Failure | undefined>();
  const saving = !!snap.busy["protection:save"];
  useEffect(() => {
    void store.loadNetworks();
  }, [snap.protection?.trusted, snap.settings?.protection?.trusted.length]);

  const mac = net?.gatewayMAC ?? "";
  const trusted = !!net?.trusted;
  const proxyWarn = snap.protection?.warnings.includes("trusted_proxy_mode");
  const live = snap.state?.phase === "connected" || snap.state?.phase === "connecting";

  const trust = async () => {
    setFailure(undefined);
    const f = await store.saveProtection((c) => ({
      ...c,
      trusted: c.trusted.some((x) => x.mac.toLowerCase() === mac.toLowerCase()) ? c.trusted : [...c.trusted, { mac, name: name.trim() || t("networks.name.default") }],
    }));
    setFailure(f);
    if (!f) setAsk(false);
  };

  return (
    <>
      <div class="page-head">
        <h1>{t("nav.networks")}</h1>
      </div>
      <p class="text2 page-lead">{t("networks.lead")}</p>
      <FailureBox failure={failure} id="networks-error" />
      {proxyWarn && (
        <section class="info warn-card" id="proxy-warning" role="status">
          <div>
            <div class="row-title">{warningText("trusted_proxy_mode")}</div>
            <p class="muted">{t("networks.proxy.hint")}</p>
          </div>
        </section>
      )}

      <section class="group" aria-labelledby="net-now">
        <h2 id="net-now">{t("networks.current")}</h2>
        {!net ? (
          <div aria-busy="true" />
        ) : mac === "" ? (
          <p class="muted" id="net-unknown">
            {t("networks.unknown")}
          </p>
        ) : (
          <dl class="facts">
            <dt>{t("networks.mac")}</dt>
            <dd class="tabular" id="net-mac">
              {shown(mac, hide)}
            </dd>
            <dt>{t("networks.status")}</dt>
            <dd id="net-status">{trusted ? t("networks.trusted.now") : t("networks.untrusted.now")}</dd>
          </dl>
        )}
        {mac !== "" && !trusted && (
          <div>
            <button
              class="button"
              id="trust-this"
              onClick={() => {
                setName("");
                setAsk(true);
              }}
            >
              {t("networks.trust")}
            </button>
          </div>
        )}
      </section>

      <section class="group" aria-labelledby="net-list">
        <h2 id="net-list">{t("networks.list")}</h2>
        {cfg.trusted.length === 0 ? (
          <p class="muted">{t("networks.list.empty")}</p>
        ) : (
          <ul class="profile-list">
            {cfg.trusted.map((n) => (
              <li key={n.mac} class="app-item">
                <span class="app-name">{n.name}</span>
                <span class="muted tabular">{shown(n.mac, hide)}</span>
                <button
                  class="link link-danger"
                  disabled={saving}
                  aria-label={t("networks.forget.one", { name: n.name })}
                  onClick={() => void store.saveProtection((c) => ({ ...c, trusted: c.trusted.filter((x) => x.mac !== n.mac) })).then(setFailure)}
                >
                  {t("networks.forget")}
                </button>
              </li>
            ))}
          </ul>
        )}
      </section>

      <Modal id="trust-dialog" open={ask} labelledBy="trust-title" onClose={() => setAsk(false)}>
        <h2 id="trust-title">{t("networks.trust.title")}</h2>
        <p>{t("networks.trust.text")}</p>
        {live && <p class="muted">{t("networks.trust.proxy")}</p>}
        <div class="custom-ua">
          <label for="trust-name">{t("networks.trust.name")}</label>
          <input id="trust-name" type="text" autocomplete="off" placeholder={t("networks.name.default")} value={name} onInput={(e) => setName((e.target as HTMLInputElement).value)} />
        </div>
        <FailureBox failure={failure} />
        <div class="dialog-actions">
          <button class="button" autofocus onClick={() => setAsk(false)}>
            {t("networks.trust.cancel")}
          </button>
          <button class="button button-danger" id="trust-confirm" disabled={saving} onClick={() => void trust()}>
            {t("networks.trust.confirm")}
          </button>
        </div>
      </Modal>
    </>
  );
}
