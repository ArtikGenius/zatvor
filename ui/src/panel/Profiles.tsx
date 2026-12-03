import { useState } from "preact/hooks";
import { errorText, t } from "../i18n";
import { store, type Snapshot } from "../store";
import type { LatencyResult, ProfileInfo, SubscriptionInfo } from "../types";
import { AddDialog } from "./AddDialog";
import { DiffCard } from "./DiffCard";
import { HappHint } from "./HappHint";
import { RemoveDialog, subName } from "./RemoveDialog";
import { SubscriptionSettings } from "./SubscriptionSettings";

function Latency({ r }: { r?: LatencyResult }) {
  if (!r) return null;
  if (r.ms !== undefined) return <span class="latency tabular">{t("latency.ms", { ms: r.ms })}</span>;
  return <span class="latency latency-bad">{errorText(r.code).text}</span>;
}

function ProfileRow({ p, snap }: { p: ProfileInfo; snap: Snapshot }) {
  const live = snap.state?.phase === "connected" || snap.state?.phase === "connecting";
  const current = live && snap.state?.profile === p.id;
  return (
    <li data-profile={p.id} class={current ? "profile-current" : ""}>
      <button
        class="profile-row"
        disabled={p.disabled}
        aria-current={current ? "true" : undefined}
        title={t("prof.connect", { name: p.name })}
        onClick={() => void store.connect(p.id)}
      >
        <span class="profile-row-name">{p.name}</span>
        <span class="badge-proto">{p.protocol ?? "json"}</span>
        <Latency r={snap.latency[p.id]} />
        {current && <span class="tag-current">{t("prof.current")}</span>}
        {p.disabled && <span class="muted">{t("prof.disabled")}</span>}
      </button>
    </li>
  );
}

function Group({ sub, snap, onRemove }: { sub: SubscriptionInfo; snap: Snapshot; onRemove: () => void }) {
  const [open, setOpen] = useState(false);
  const diff = snap.diffs[sub.id];
  const items = snap.profiles.filter((p) => p.subscription === sub.id);
  const updating = !!snap.busy[`update:${sub.id}`];
  const hint = sub.happHint && !snap.hintsClosed.includes(sub.id);
  const limit = errorText("device_limit");
  return (
    <section class="group" data-sub={sub.id} aria-labelledby={`group-${sub.id}`}>
      <div class="group-head">
        <div class="group-title">
          <h2 id={`group-${sub.id}`}>{subName(sub)}</h2>
          <span class="muted">{sub.manual ? t("prof.count", { n: items.length }) : `${sub.host} · ${t("prof.count", { n: items.length })}`}</span>
        </div>
        <div class="group-actions">
          {!sub.manual && (
            <>
              <button class="link" disabled={updating} onClick={() => void store.updateSubscription(sub.id)}>
                {updating ? t("sub.updating") : t("sub.update")}
              </button>
              <button class="link" aria-expanded={open} aria-controls={`sub-settings-${sub.id}`} onClick={() => setOpen(!open)}>
                {t("sub.settings")}
              </button>
            </>
          )}
          <button class="link link-danger" onClick={onRemove}>
            {t("sub.remove")}
          </button>
        </div>
      </div>
      {diff && <DiffCard diff={diff} onClose={() => store.closeDiff(sub.id)} />}
      {hint && <HappHint sub={sub} snap={snap} />}
      {sub.hwidLimitReached && (
        <section class="card card-warn" id={`limit-${sub.id}`} role="note">
          <strong>{t("limit.title")}</strong>
          <p>{limit.text}</p>
          <p class="muted">{limit.hint}</p>
        </section>
      )}
      {sub.announce && (
        <section class="card" id={`announce-${sub.id}`} role="note">
          <strong>{t("announce.title")}</strong>
          <p>{sub.announce}</p>
        </section>
      )}
      {open && !sub.manual && <SubscriptionSettings sub={sub} snap={snap} />}
      {items.length === 0 ? <p class="muted">{t("prof.none")}</p> : <ul class="profile-list">{items.map((p) => <ProfileRow key={p.id} p={p} snap={snap} />)}</ul>}
    </section>
  );
}

/** Profiles grouped by subscription: connect, latency, add, update, settings and remove. */
export function Profiles({ snap }: { snap: Snapshot }) {
  const [adding, setAdding] = useState(false);
  const [removing, setRemoving] = useState<string | undefined>();
  const testing = !!snap.busy.latency;
  // The manual subscription goes last.
  const subs = [...snap.subscriptions].sort((a, b) => Number(a.manual) - Number(b.manual));
  return (
    <>
      <div class="page-head">
        <h1>{t("prof.title")}</h1>
        <div class="page-actions">
          <button class="button" disabled={testing || snap.profiles.length === 0} onClick={() => void store.testLatency()}>
            {testing ? t("prof.latency.running") : t("prof.latency")}
          </button>
          <button id="add-subscription" class="button button-strong" onClick={() => setAdding(true)}>
            {t("prof.add")}
          </button>
        </div>
      </div>
      {subs.length === 0 && <p class="muted">{t("prof.empty")}</p>}
      {subs.map((s) => (
        <Group key={s.id} sub={s} snap={snap} onRemove={() => setRemoving(s.id)} />
      ))}
      <AddDialog open={adding} snap={snap} onClose={() => setAdding(false)} />
      <RemoveDialog sub={snap.subscriptions.find((s) => s.id === removing)} snap={snap} onClose={() => setRemoving(undefined)} />
    </>
  );
}
