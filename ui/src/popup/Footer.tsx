import { useEffect, useRef, useState } from "preact/hooks";
import { t } from "../i18n";
import { canCheck as checkable } from "../protection";
import { store, type Snapshot } from "../store";

type Step = { kind: "closed" } | { kind: "menu" } | { kind: "confirm"; minutes: 15 | 60 };

/** Pause (D2): a menu of two spans, then the warning, and only the confirm sends the request. */
function PauseFlow({ step, setStep }: { step: Step; setStep: (s: Step) => void }) {
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (step.kind === "closed") return;
    const down = (e: MouseEvent) => {
      const target = e.target as HTMLElement;
      if (!ref.current?.contains(target) && !target.closest("#pause")) setStep({ kind: "closed" });
    };
    const key = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.stopPropagation();
        setStep({ kind: "closed" });
      }
    };
    document.addEventListener("mousedown", down);
    document.addEventListener("keydown", key, true);
    ref.current?.querySelector<HTMLElement>("button")?.focus();
    return () => {
      document.removeEventListener("mousedown", down);
      document.removeEventListener("keydown", key, true);
    };
  }, [step.kind]);

  if (step.kind === "menu") {
    return (
      <div class="menu pause-menu" role="menu" aria-label={t("protect.pause.menu")} ref={ref}>
        <button role="menuitem" id="pause-15" onClick={() => setStep({ kind: "confirm", minutes: 15 })}>
          {t("protect.pause.15")}
        </button>
        <button role="menuitem" id="pause-60" onClick={() => setStep({ kind: "confirm", minutes: 60 })}>
          {t("protect.pause.60")}
        </button>
      </div>
    );
  }
  if (step.kind === "confirm") {
    return (
      <section class="card pause-confirm" id="pause-warning" role="alertdialog" aria-labelledby="pause-warning-text" ref={ref}>
        <div class="paused-title" id="pause-warning-text">
          {t("protect.pause.warning")}
        </div>
        <div class="muted">{t("protect.pause.warning.hint", { span: t(`protect.pause.span.${step.minutes}`) })}</div>
        <div class="conflict-buttons">
          <button class="button" id="pause-cancel" onClick={() => setStep({ kind: "closed" })}>
            {t("protect.pause.cancel")}
          </button>
          <button
            class="button button-warn"
            id="pause-confirm"
            onClick={() => {
              setStep({ kind: "closed" });
              void store.pauseProtection(step.minutes);
            }}
          >
            {t("protect.pause.confirm")}
          </button>
        </div>
      </section>
    );
  }
  return null;
}

export function Footer({ snap }: { snap: Snapshot }) {
  const canCheck = checkable(snap.state?.phase, snap.protection, !!snap.checking);
  const prot = snap.protection;
  const [step, setStep] = useState<Step>({ kind: "closed" });
  const protect = !!prot?.enabled;
  const canPause = protect && !prot!.pausedUntil && !snap.busy["protect:pause"];
  return (
    <footer class={`footer${protect ? " footer-3" : ""}`}>
      {protect && (
        <>
          <PauseFlow step={step} setStep={setStep} />
          <button
            id="pause"
            aria-haspopup="menu"
            aria-expanded={step.kind === "menu"}
            disabled={!canPause}
            onClick={() => setStep(step.kind === "closed" ? { kind: "menu" } : { kind: "closed" })}
          >
            {t("popup.pause")}
          </button>
        </>
      )}
      <button id="check" disabled={!canCheck} onClick={() => void store.check()}>
        {t("popup.check")}
      </button>
      <button id="panel" onClick={() => store.openPanel()}>
        {t("popup.panel")}
      </button>
    </footer>
  );
}
