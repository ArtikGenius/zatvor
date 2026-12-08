import { useEffect, useState } from "preact/hooks";
import { getLang, t } from "../i18n";
import { Toggle } from "../popup/Toggle";
import { ruleText } from "../protection";
import { appLabel, byCategory, catalogName, customApp, hasApp, nextGroupId, TUNNEL_ONLY, type CustomKind } from "../protectionEdit";
import { store, EMPTY_PROTECTION, type Failure, type Snapshot } from "../store";
import type { AppRef, ProtectionConfig } from "../types";
import { Modal } from "./Modal";

export function FailureBox({ failure, id }: { failure?: Failure; id?: string }) {
  if (!failure) return null;
  return (
    <div class="failure" id={id} role="alert">
      <div>{failure.text}</div>
      <div class="muted">{failure.hint}</div>
    </div>
  );
}

const KINDS: CustomKind[] = ["path", "exe", "args"];

/** "Своя программа": a file (the file dialog gives its path), an exe name, or a part of the command line. */
function CustomApp({ cfg, target, onAdd }: { cfg: ProtectionConfig; target: string; onAdd: (a: AppRef) => void }) {
  const [kind, setKind] = useState<CustomKind>("path");
  const [text, setText] = useState("");
  const [error, setError] = useState("");
  const submit = () => {
    const r = customApp(kind, text);
    if ("error" in r) return setError(r.error);
    if (hasApp(cfg, r.app)) return setError("apps.custom.dup");
    onAdd(r.app);
    setText("");
    setError("");
  };
  return (
    <section class="block" aria-labelledby="custom-title">
      <h2 id="custom-title">{t("apps.custom.title")}</h2>
      <fieldset class="field-group">
        <legend>{t("apps.custom.kind")}</legend>
        <div class="choices">
          {KINDS.map((k) => (
            <label class="radio" key={k}>
              <input
                type="radio"
                name="custom-kind"
                checked={kind === k}
                onChange={() => {
                  setKind(k);
                  setError("");
                }}
              />
              <span>{t(`apps.custom.${k}`)}</span>
            </label>
          ))}
        </div>
      </fieldset>
      <div class="inline">
        <input
          id="custom-value"
          type="text"
          spellcheck={false}
          autocomplete="off"
          aria-label={t(`apps.custom.${kind}`)}
          aria-describedby="custom-hint"
          aria-invalid={error ? "true" : undefined}
          value={text}
          onInput={(e) => {
            setText((e.target as HTMLInputElement).value);
            setError("");
          }}
          onKeyDown={(e) => e.key === "Enter" && submit()}
        />
        {kind === "path" && (
          <button
            class="button"
            id="custom-pick"
            onClick={() =>
              void store.pickPath().then((v) => {
                if (v !== undefined) {
                  setText(v);
                  setError("");
                }
              })
            }
          >
            {t("apps.custom.pick")}
          </button>
        )}
      </div>
      <p class="muted" id="custom-hint">
        {t(`apps.custom.${kind}.hint`)}
      </p>
      {error && (
        <p class="warn-text" id="custom-error" role="alert">
          {t(error)}
        </p>
      )}
      <div>
        <button class="button" id="custom-add" data-target={target} onClick={submit}>
          {t("apps.custom.add")}
        </button>
      </div>
    </section>
  );
}

/** Programs: the master switch, the groups with their apps, and where more come from. */
export function Apps({ snap }: { snap: Snapshot }) {
  const cfg = snap.settings?.protection ?? EMPTY_PROTECTION;
  const lang = getLang();
  const catalog = snap.apps ?? [];
  const [failure, setFailure] = useState<Failure | undefined>();
  const [confirmOff, setConfirmOff] = useState(false);
  // The group whose removal waits for a confirm.
  const [removing, setRemoving] = useState<{ id: string; name: string } | undefined>();
  const [target, setTarget] = useState("");
  const [groupName, setGroupName] = useState("");
  const saving = !!snap.busy["protection:save"];
  useEffect(() => {
    void store.loadApps();
  }, []);
  const to = cfg.groups.some((g) => g.id === target) ? target : (cfg.groups[0]?.id ?? "");

  const save = async (change: (c: ProtectionConfig) => ProtectionConfig): Promise<boolean> => {
    setFailure(undefined);
    const f = await store.saveProtection(change);
    setFailure(f);
    return !f;
  };
  const addApp = (a: AppRef) =>
    save((c) => {
      if (c.groups.length === 0) return { ...c, groups: [{ id: "g1", name: t("apps.group.default"), apps: [a], rule: TUNNEL_ONLY }] };
      const id = c.groups.some((g) => g.id === to) ? to : c.groups[0].id;
      return { ...c, groups: c.groups.map((g) => (g.id === id ? { ...g, apps: [...g.apps, a] } : g)) };
    });
  const removeApp = (gid: string, i: number) =>
    save((c) => ({ ...c, groups: c.groups.map((g) => (g.id === gid ? { ...g, apps: g.apps.filter((_, j) => j !== i) } : g)) }));
  const move = (from: string, i: number, dest: string) =>
    save((c) => {
      const app = c.groups.find((g) => g.id === from)?.apps[i];
      if (!app || from === dest) return c;
      return {
        ...c,
        groups: c.groups.map((g) =>
          g.id === from ? { ...g, apps: g.apps.filter((_, j) => j !== i) } : g.id === dest ? { ...g, apps: [...g.apps, app] } : g,
        ),
      };
    });
  const createGroup = async () => {
    const name = groupName.trim();
    if (!name) return;
    if (await save((c) => ({ ...c, groups: [...c.groups, { id: nextGroupId(c.groups), name, apps: [], rule: TUNNEL_ONLY }] }))) setGroupName("");
  };

  return (
    <>
      <div class="page-head">
        <h1>{t("nav.apps")}</h1>
      </div>
      <div class="setting master">
        <div class="setting-text">
          <div class="row-title">{t("apps.master")}</div>
          <p class="muted">{t("apps.master.text")}</p>
        </div>
        <Toggle
          id="protection-master"
          on={cfg.enabled}
          disabled={!snap.settings || saving}
          label={t("apps.master")}
          onClick={() => (cfg.enabled ? setConfirmOff(true) : void save((c) => ({ ...c, enabled: true })))}
        />
      </div>
      <FailureBox failure={failure} id="apps-error" />

      {cfg.groups.length === 0 && <p class="empty text2">{t("apps.empty")}</p>}
      {cfg.groups.map((g) => (
        <section key={g.id} class="group" id={`group-${g.id}`} aria-labelledby={`group-title-${g.id}`}>
          <div class="group-head">
            <div class="group-title">
              <h2 id={`group-title-${g.id}`}>{g.name}</h2>
              <span class="muted">{t("apps.group.rule", { rule: ruleText(g.rule, lang) })}</span>
            </div>
            <div class="group-actions">
              <a href="#allowed">{t("apps.rule.edit")}</a>
              {g.apps.length === 0 && (
                <button class="link link-danger" disabled={saving} onClick={() => setRemoving({ id: g.id, name: g.name })}>
                  {t("apps.group.remove")}
                </button>
              )}
            </div>
          </div>
          <ul class="profile-list app-list">
            {g.apps.map((a, i) => (
              <li key={`${i}-${a.catalog ?? a.path ?? a.exe ?? a.args}`} class="app-item">
                <span class="app-name">{appLabel(a, catalog, lang)}</span>
                {cfg.groups.length > 1 && (
                  <select
                    aria-label={t("apps.move", { name: appLabel(a, catalog, lang) })}
                    value={g.id}
                    disabled={saving}
                    onChange={(e) => void move(g.id, i, (e.target as HTMLSelectElement).value)}
                  >
                    {cfg.groups.map((x) => (
                      <option key={x.id} value={x.id}>
                        {x.name}
                      </option>
                    ))}
                  </select>
                )}
                <button class="link link-danger" disabled={saving} onClick={() => void removeApp(g.id, i)}>
                  {t("apps.remove")}
                </button>
              </li>
            ))}
          </ul>
        </section>
      ))}

      <section class="group" aria-labelledby="new-group-title">
        <h2 id="new-group-title">{t("apps.group.new")}</h2>
        <div class="inline">
          <input
            id="group-name"
            type="text"
            autocomplete="off"
            aria-label={t("apps.group.name")}
            placeholder={t("apps.group.name")}
            value={groupName}
            onInput={(e) => setGroupName((e.target as HTMLInputElement).value)}
            onKeyDown={(e) => e.key === "Enter" && void createGroup()}
          />
          <button class="button" id="group-create" disabled={saving || !groupName.trim()} onClick={() => void createGroup()}>
            {t("apps.group.create")}
          </button>
        </div>
      </section>

      <section class="group" aria-labelledby="catalog-title">
        <div class="group-head">
          <h2 id="catalog-title">{t("apps.add.title")}</h2>
          {cfg.groups.length > 1 && (
            <label class="inline-label">
              <span>{t("apps.add.to")}</span>
              <select id="add-target" value={to} onChange={(e) => setTarget((e.target as HTMLSelectElement).value)}>
                {cfg.groups.map((g) => (
                  <option key={g.id} value={g.id}>
                    {g.name}
                  </option>
                ))}
              </select>
            </label>
          )}
        </div>
        {byCategory(catalog).map(({ category, apps }) => (
          <div key={category} class="catalog-cat" data-category={category}>
            <h3>{t(`apps.cat.${category}`) || category}</h3>
            <ul class="profile-list">
              {apps.map((a) => {
                const ref: AppRef = { catalog: a.id };
                const added = hasApp(cfg, ref);
                return (
                  <li key={a.id} class="app-item">
                    <span class="app-name">{catalogName(a, lang)}</span>
                    <span class="muted">{a.running ? (a.terminal ? t("first.apps.terminal") : t("first.apps.running")) : a.installed ? t("first.apps.installed") : ""}</span>
                    {added ? (
                      <span class="muted">{t("apps.added")}</span>
                    ) : (
                      <button class="button" disabled={saving} aria-label={t("apps.add.app", { name: catalogName(a, lang) })} onClick={() => void addApp(ref)}>
                        {t("apps.add")}
                      </button>
                    )}
                  </li>
                );
              })}
            </ul>
          </div>
        ))}
      </section>

      <CustomApp cfg={cfg} target={to} onAdd={(a) => void addApp(a)} />

      <Modal id="group-remove-dialog" open={!!removing} labelledBy="group-remove-title" onClose={() => setRemoving(undefined)}>
        <h2 id="group-remove-title">{t("apps.group.remove.title", { name: removing?.name ?? "" })}</h2>
        <p class="muted" id="group-remove-text">
          {t("apps.group.remove.text")}
        </p>
        <div class="dialog-actions">
          <button class="button" autofocus onClick={() => setRemoving(undefined)}>
            {t("apps.group.remove.cancel")}
          </button>
          <button
            class="button button-danger"
            id="group-remove-confirm"
            disabled={saving}
            onClick={() => {
              const id = removing?.id;
              void save((c) => ({ ...c, groups: c.groups.filter((x) => x.id !== id) })).then((ok) => {
                if (ok) setRemoving(undefined);
              });
            }}
          >
            {t("apps.group.remove.confirm")}
          </button>
        </div>
      </Modal>

      <Modal id="off-dialog" open={confirmOff} labelledBy="off-title" onClose={() => setConfirmOff(false)}>
        <h2 id="off-title">{t("apps.off.title")}</h2>
        <p class="muted">{t("apps.off.text")}</p>
        <div class="dialog-actions">
          <button class="button" autofocus onClick={() => setConfirmOff(false)}>
            {t("apps.off.cancel")}
          </button>
          <button
            class="button button-danger"
            id="off-confirm"
            disabled={saving}
            onClick={() =>
              void save((c) => ({ ...c, enabled: false })).then((ok) => {
                if (ok) setConfirmOff(false);
              })
            }
          >
            {t("apps.off.confirm")}
          </button>
        </div>
      </Modal>
    </>
  );
}
