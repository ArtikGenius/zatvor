import { useEffect, useState } from "preact/hooks";
import { errorText, t } from "../i18n";
import { findConflict, ConflictCard } from "../popup/ConflictCard";
import { Toggle } from "../popup/Toggle";
import { store, useSnapshot, type Failure, type Snapshot } from "../store";
import type { ProfileInfo } from "../types";
import "./firstrun.css";

type Step = "link" | "connect" | "done";

const OS_NAMES: Record<string, string> = { windows: "Windows", darwin: "macOS", macos: "macOS", linux: "Linux" };

function Rail({ step }: { step: Step }) {
  const steps: [Step, string][] = [
    ["link", t("first.step1")],
    ["connect", t("first.step2")],
    ["done", t("first.step3")],
  ];
  const at = steps.findIndex(([s]) => s === step);
  return (
    <aside class="first-rail">
      <svg width="88" height="88" viewBox="0 0 128 128" aria-hidden="true" class="first-mark">
        <defs>
          <clipPath id="first-clip">
            <circle cx="64" cy="64" r="56" />
          </clipPath>
        </defs>
        <g clip-path="url(#first-clip)">
          <path d="M64.0 8.0L75.9 118.7M112.5 36.0L22.6 101.7M112.5 92.0L10.7 47.0M64.0 120.0L52.1 9.3M15.5 92.0L105.4 26.3M15.5 36.0L117.3 81.0" fill="none" />
        </g>
        <circle cx="64" cy="64" r="56" fill="none" />
      </svg>
      <ol aria-label={t("first.steps")}>
        {steps.map(([s, label], i) => (
          <li key={s} aria-current={i === at ? "step" : undefined} class={i === at ? "step-now" : i < at ? "step-done" : "step-next"}>
            <span class="tabular">{i + 1}</span>
            <span>{label}</span>
          </li>
        ))}
      </ol>
      <div class="first-footer">{t("first.footer")}</div>
    </aside>
  );
}

function ErrorBox({ failure, id }: { failure: Failure; id: string }) {
  return (
    <div class="failure" id={id} role="alert">
      <div>{failure.text}</div>
      <div class="muted">{failure.hint}</div>
    </div>
  );
}

function LinkStep({ snap, onAdded }: { snap: Snapshot; onAdded: (profiles: ProfileInfo[]) => void }) {
  const [text, setText] = useState("");
  const [error, setError] = useState<Failure | undefined>();
  const sending = !!snap.busy.import;
  const os = OS_NAMES[snap.info?.os ?? ""] ?? snap.info?.os ?? "";

  const submit = async () => {
    if (sending || !text.trim()) return;
    setError(undefined);
    const r = await store.importText(text);
    if (r === "skipped") return;
    if ("hint" in r) {
      setError(r);
      return;
    }
    setText("");
    const mine = store.snap.profiles.filter((p) => p.subscription === r.subscription.id && !p.disabled);
    if (mine.length === 0) {
      setError({ text: t("first.empty"), hint: errorText("empty").hint });
      return;
    }
    onAdded(mine);
  };

  return (
    <>
      <h1>{t("first.title")}</h1>
      <p class="text2 first-lead">{t("first.text")}</p>
      <div class="first-field">
        <label for="first-link">{t("first.label")}</label>
        <textarea
          id="first-link"
          rows={1}
          spellcheck={false}
          autocomplete="off"
          value={text}
          onInput={(e) => {
            setText((e.target as HTMLTextAreaElement).value);
            setError(undefined);
          }}
        />
      </div>
      <div class="info" id="first-device">
        <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true">
          <circle cx="12" cy="12" r="9" />
          <path d="M12 11v5M12 8h.01" />
        </svg>
        <span>{t("first.device", { os: os || "—" })}</span>
      </div>
      {error && <ErrorBox failure={error} id="first-error" />}
      <div class="first-spacer" />
      <div class="first-actions">
        <button
          class="link"
          onClick={() =>
            void store.pickFile().then((v) => {
              if (v !== undefined) {
                setText(v.replace(/^﻿/, ""));
                setError(undefined);
              }
            })
          }
        >
          {t("first.file")}
        </button>
        <button id="first-submit" class="button button-strong button-lg" disabled={sending || !text.trim()} onClick={() => void submit()}>
          {sending ? t("first.adding") : t("first.add")}
        </button>
      </div>
    </>
  );
}

function ConnectStep({ snap, profiles, onDone, onSkip }: { snap: Snapshot; profiles: ProfileInfo[]; onDone: () => void; onSkip: () => void }) {
  // "picking" when the subscription has several servers; the first one connects at once.
  const [phase, setPhase] = useState<"picking" | "requesting" | "waiting" | "failed">(profiles.length > 1 ? "picking" : "requesting");
  const [failure, setFailure] = useState<Failure | undefined>();
  const [chosen, setChosen] = useState(profiles[0].id);

  const connect = (id: string) => {
    setChosen(id);
    setFailure(undefined);
    setPhase("requesting");
    void store.connectFirst(id).then((f) => {
      if (f) {
        setFailure(f);
        setPhase("failed");
      } else setPhase("waiting");
    });
  };

  useEffect(() => {
    if (profiles.length === 1) connect(profiles[0].id);
  }, []);

  // After the request answered, the daemon's state decides.
  const st = snap.state;
  useEffect(() => {
    if (phase !== "waiting" || !st) return;
    if (st.phase === "connected") onDone();
    else if (st.phase === "failed" || st.phase === "degraded") {
      setFailure(errorText(st.error?.code));
      setPhase("failed");
    }
  }, [phase, st?.phase, st?.error?.code]);

  const conflict = phase === "failed" ? findConflict(snap) : undefined;

  if (phase === "picking") {
    return (
      <>
        <h1>{t("first.pick.title")}</h1>
        <p class="text2 first-lead">{t("first.pick.text")}</p>
        <ul class="profile-list first-servers" id="first-servers">
          {profiles.map((p) => (
            <li key={p.id}>
              <button class="profile-row" onClick={() => connect(p.id)}>
                <span class="profile-row-name">{p.name}</span>
                {p.protocol && <span class="badge-proto">{p.protocol}</span>}
              </button>
            </li>
          ))}
        </ul>
      </>
    );
  }
  if (phase === "failed") {
    return (
      <>
        <h1>{t("first.failed.title")}</h1>
        {failure && <ErrorBox failure={failure} id="first-error" />}
        {conflict && <ConflictCard conflict={conflict} />}
        <div class="first-spacer" />
        <div class="first-actions">
          <button class="link" id="first-skip" onClick={onSkip}>
            {t("first.skip")}
          </button>
          <button id="first-retry" class="button button-strong button-lg" disabled={!!snap.busy.connect} onClick={() => connect(chosen)}>
            {t("first.retry")}
          </button>
        </div>
      </>
    );
  }
  return (
    <>
      <h1>{t("first.connecting.title")}</h1>
      <p class="text2 first-lead" role="status">
        {t("first.connecting.text")}
      </p>
      <progress aria-label={t("first.connecting.title")} />
    </>
  );
}

function DoneStep({ snap, onFinish }: { snap: Snapshot; onFinish: () => void }) {
  const ip = snap.state?.check.ipv4 || snap.state?.check.ipv6 || "";
  const dev = !!snap.settings?.devTools;
  return (
    <>
      <h1>{t("first.done.title")}</h1>
      <p class="text2 first-lead" id="first-ip">
        {ip ? t("first.done.text", { ip }) : t("first.done.text.noip")}
      </p>
      <div class="info" id="first-tray">
        <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true">
          <circle cx="12" cy="12" r="9" />
          <path d="M12 11v5M12 8h.01" />
        </svg>
        <span>{t("first.done.tray")}</span>
      </div>
      <div class="device first-dev">
        <div class="device-text">
          <div class="row-title">{t("first.done.dev")}</div>
          <p class="muted">{t("first.done.dev.text")}</p>
        </div>
        <Toggle id="first-devtools" on={dev} disabled={!snap.settings} label={t("first.done.dev")} onClick={() => void store.setDevTools(!dev)} />
      </div>
      <div class="first-spacer" />
      <div class="first-actions first-actions-end">
        <button id="first-finish" class="button button-strong button-lg" onClick={onFinish}>
          {t("first.done.button")}
        </button>
      </div>
    </>
  );
}

/** First run: paste a link (or open a file), connect, done. Shown by the panel while there is nothing to connect to. */
export function FirstRun({ onFinish }: { onFinish: () => void }) {
  const snap = useSnapshot();
  const [step, setStep] = useState<Step>("link");
  const [profiles, setProfiles] = useState<ProfileInfo[]>([]);
  return (
    <div class="first" data-step={step}>
      <Rail step={step} />
      <div class="first-main">
        {step === "link" && (
          <LinkStep
            snap={snap}
            onAdded={(p) => {
              setProfiles(p);
              setStep("connect");
            }}
          />
        )}
        {step === "connect" && <ConnectStep snap={snap} profiles={profiles} onDone={() => setStep("done")} onSkip={onFinish} />}
        {step === "done" && <DoneStep snap={snap} onFinish={onFinish} />}
      </div>
    </div>
  );
}
