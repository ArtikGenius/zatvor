import { useEffect, useRef } from "preact/hooks";
import { t } from "../i18n";
import { store, useSnapshot } from "../store";
import type { Settings } from "../types";

const THEMES: Settings["ui"]["theme"][] = ["system", "light", "dark"];
const LANGS: Settings["ui"]["lang"][] = ["", "ru", "en"];

/** The "…" menu: theme, language, quit. Closes on Escape or a click outside. */
export function Menu({ onClose }: { onClose: () => void }) {
  const snap = useSnapshot();
  const ref = useRef<HTMLDivElement>(null);
  const ui = snap.settings?.ui;

  useEffect(() => {
    const down = (e: MouseEvent) => {
      const target = e.target as HTMLElement;
      if (!ref.current?.contains(target) && !target.closest("#open-menu")) onClose();
    };
    const key = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.stopPropagation();
        onClose();
      }
    };
    document.addEventListener("mousedown", down);
    document.addEventListener("keydown", key, true);
    ref.current?.querySelector<HTMLElement>("button")?.focus();
    return () => {
      document.removeEventListener("mousedown", down);
      document.removeEventListener("keydown", key, true);
    };
  }, []);

  return (
    <div class="menu" role="menu" ref={ref}>
      <div class="menu-label">{t("menu.theme")}</div>
      {THEMES.map((v) => (
        <button
          key={v}
          role="menuitemradio"
          aria-checked={(ui?.theme ?? "system") === v}
          onClick={() => void store.setPref({ theme: v })}
        >
          {t(`theme.${v}`)}
        </button>
      ))}
      <div class="menu-label">{t("menu.lang")}</div>
      {LANGS.map((v) => (
        <button key={v} role="menuitemradio" aria-checked={(ui?.lang ?? "") === v} onClick={() => void store.setPref({ lang: v })}>
          {t(`lang.${v || "system"}`)}
        </button>
      ))}
      <div class="menu-sep" />
      <button role="menuitem" onClick={() => store.quit()}>
        {t("menu.quit")}
      </button>
    </div>
  );
}
