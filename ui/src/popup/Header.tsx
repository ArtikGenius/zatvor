import { useState } from "preact/hooks";
import { t } from "../i18n";
import { store } from "../store";
import { Menu } from "./Menu";

export function Header() {
  const [open, setOpen] = useState(false);
  return (
    <header class="header">
      <div class="brand">
        <svg width="20" height="20" viewBox="0 0 24 24" aria-hidden="true" class="brand-mark">
          <circle cx="12" cy="12" r="10" />
          <path d="M12.0 2.0L21.2 15.9M20.7 7.0L13.2 21.9M20.7 17.0L4.0 18.0M12.0 22.0L2.8 8.1M3.3 17.0L10.8 2.1M3.3 7.0L20.0 6.0" />
        </svg>
        <span class="brand-name">{t("app.name")}</span>
      </div>
      <div class="header-buttons">
        <button class="icon-button" id="open-panel" aria-label={t("popup.panel.open")} onClick={() => store.openPanel()}>
          <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true">
            <rect x="3" y="4" width="18" height="16" rx="2" />
            <path d="M9 4v16" />
          </svg>
        </button>
        <button
          class="icon-button"
          id="open-menu"
          aria-haspopup="menu"
          aria-expanded={open}
          aria-label={t("popup.menu")}
          onClick={() => setOpen(!open)}
        >
          <svg width="16" height="16" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
            <circle cx="5" cy="12" r="1.8" />
            <circle cx="12" cy="12" r="1.8" />
            <circle cx="19" cy="12" r="1.8" />
          </svg>
        </button>
      </div>
      {open && <Menu onClose={() => setOpen(false)} />}
    </header>
  );
}
