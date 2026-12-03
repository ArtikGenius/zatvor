import { useEffect } from "preact/hooks";
import { store, useSnapshot } from "../store";
import { ConflictCard, findConflict } from "./ConflictCard";
import { DaemonDown } from "./DaemonDown";
import { DevToolsRow } from "./DevToolsRow";
import { Footer } from "./Footer";
import { Header } from "./Header";
import { Hero } from "./Hero";
import { ProfileCard } from "./ProfileCard";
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
  return (
    <div class="popup" data-daemon={snap.daemon}>
      <Header />
      {snap.daemon === "down" || snap.daemon === "starting" ? (
        <DaemonDown snap={snap} />
      ) : snap.state ? (
        <main class="body">
          {snap.state.safe && <SafeBadge />}
          <Hero snap={snap} />
          {conflict && <ConflictCard conflict={conflict} />}
          <ProfileCard snap={snap} />
          <DevToolsRow snap={snap} />
        </main>
      ) : (
        <main class="body" aria-busy="true" />
      )}
      <Toast notice={snap.notice} />
      <Footer snap={snap} />
    </div>
  );
}
