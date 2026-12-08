import { useEffect, useState } from "preact/hooks";
import { t } from "../i18n";
import { DaemonDown } from "../popup/DaemonDown";
import { Toast } from "../popup/Toast";
import { useSnapshot } from "../store";
import { FirstRun } from "../firstrun/FirstRun";
import { About } from "./About";
import { Allowed } from "./Allowed";
import { Apps } from "./Apps";
import { Checks } from "./Checks";
import { Networks } from "./Networks";
import { Overview } from "./Overview";
import { Profiles } from "./Profiles";
import { Routing } from "./Routing";
import { SectionBoundary } from "./SectionBoundary";
import { Settings } from "./Settings";
import { History } from "./Stats";

const SECTIONS = ["overview", "profiles", "routing", "apps", "allowed", "networks", "checks", "stats", "settings", "about"] as const;
type Section = (typeof SECTIONS)[number];

function fromHash(): Section {
  const h = location.hash.replace(/^#/, "");
  return (SECTIONS as readonly string[]).includes(h) ? (h as Section) : "overview";
}

/** The panel: the section list on the left, the chosen section on the right. The hash keeps the section across a reload. */
export function Shell() {
  const snap = useSnapshot();
  const [section, setSection] = useState<Section>(fromHash());
  useEffect(() => {
    const on = () => setSection(fromHash());
    window.addEventListener("hashchange", on);
    return () => window.removeEventListener("hashchange", on);
  }, []);

  // First run starts when there is nothing to connect to, and stays until the user finishes it (the lists fill in the middle of it).
  const empty = !!snap.state && snap.subscriptions.length === 0 && snap.profiles.length === 0;
  const [firstRun, setFirstRun] = useState(false);
  useEffect(() => {
    if (empty) setFirstRun(true);
  }, [empty]);
  if (firstRun && snap.daemon === "up") {
    return (
      <div class="shell">
        <FirstRun onFinish={() => setFirstRun(false)} />
        <Toast notice={snap.notice} />
      </div>
    );
  }

  const unavailable = snap.daemon === "down" || snap.daemon === "starting";
  return (
    <div class="shell" data-daemon={snap.daemon}>
      <nav aria-label={t("nav.label")}>
        <div class="brand">
          <svg width="24" height="24" viewBox="0 0 24 24" aria-hidden="true" class="brand-mark">
            <circle cx="12" cy="12" r="10" />
            <path d="M12.0 2.0L21.2 15.9M20.7 7.0L13.2 21.9M20.7 17.0L4.0 18.0M12.0 22.0L2.8 8.1M3.3 17.0L10.8 2.1M3.3 7.0L20.0 6.0" />
          </svg>
          <span class="brand-name">{t("app.name")}</span>
        </div>
        {SECTIONS.map((s) => (
          <a key={s} href={`#${s}`} aria-current={section === s ? "page" : undefined} class={s === "about" ? "nav-about" : ""}>
            {t(`nav.${s}`)}
          </a>
        ))}
      </nav>
      <main>
        {unavailable ? (
          <DaemonDown snap={snap} />
        ) : snap.state ? (
          <SectionBoundary key={section}>
            {section === "overview" ? (
            <Overview snap={snap} />
          ) : section === "profiles" ? (
            <Profiles snap={snap} />
          ) : section === "routing" ? (
            <Routing snap={snap} />
          ) : section === "apps" ? (
            <Apps snap={snap} />
          ) : section === "allowed" ? (
            <Allowed snap={snap} />
          ) : section === "networks" ? (
            <Networks snap={snap} />
          ) : section === "checks" ? (
            <Checks snap={snap} />
          ) : section === "stats" ? (
            <History snap={snap} />
          ) : section === "settings" ? (
            <Settings snap={snap} />
          ) : (
            <About snap={snap} />
          )}
          </SectionBoundary>
        ) : (
          <div aria-busy="true" />
        )}
      </main>
      <Toast notice={snap.notice} />
    </div>
  );
}

