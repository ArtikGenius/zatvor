import { useEffect } from "preact/hooks";
import { frozenGroups } from "../protection";
import { store, useSnapshot } from "../store";
import { ConflictCard, findConflict } from "./ConflictCard";
import { DaemonDown } from "./DaemonDown";
import { DevToolsRow } from "./DevToolsRow";
import { Footer } from "./Footer";
import { Header } from "./Header";
import { Hero } from "./Hero";
import { OnlyHero } from "./OnlyHero";
import { Paused } from "./Paused";
import { ProfileCard } from "./ProfileCard";
import { OnlyCard, Protection } from "./Protection";
import { SafeBadge } from "./SafeBadge";
import { Toast } from "./Toast";

export function Popup() {
  const snap = useSnapshot();
  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      if (e.key === "Escape") store.hidePopup();
    };
    document.addEventListener("keydown", key);
    return () => document.removeEventListener("keydown", key);
  }, []);

  const conflict = findConflict(snap);
  const prot = snap.protection;
  const only = !!prot?.enabled && prot.mode === "protection-only";
  const up = snap.daemon !== "down" && snap.daemon !== "starting";
  const frozen = up && frozenGroups(prot).length > 0;
  return (
    <div class="popup" data-daemon={snap.daemon}>
      {frozen ? (
        <Paused snap={snap} />
      ) : (
        <>
          <Header />
          {!up ? (
            <DaemonDown snap={snap} />
          ) : snap.state ? (
            <main class="body">
              {snap.state.safe && <SafeBadge />}
              {only && prot ? <OnlyHero prot={prot} hideIP={!!snap.settings?.ui.hideIP} /> : <Hero snap={snap} />}
              {conflict && <ConflictCard conflict={conflict} />}
              {only ? <OnlyCard onHelp={() => store.openPanel()} /> : <ProfileCard snap={snap} />}
              {prot?.enabled && <Protection snap={snap} prot={prot} />}
              <DevToolsRow snap={snap} />
            </main>
          ) : (
            <main class="body" aria-busy="true" />
          )}
        </>
      )}
      <Toast notice={snap.notice} />
      {!frozen && <Footer snap={snap} />}
    </div>
  );
}
