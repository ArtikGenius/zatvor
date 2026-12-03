//! The tray icon (state ring, tooltip, menu) and the popup it opens: a
//! pre-created hidden 360×560 window next to the icon that hides when it
//! loses focus.

use std::sync::Mutex;
use std::time::{Duration, Instant};

use tauri::image::Image;
use tauri::menu::{Menu, MenuItem};
use tauri::tray::{MouseButton, MouseButtonState, TrayIconBuilder, TrayIconEvent};
use tauri::{AppHandle, Manager, Rect, WebviewUrl, WebviewWindow, WebviewWindowBuilder, WindowEvent};

use crate::icon::{self, Phase};
use crate::place;

pub const ID: &str = "main";
const POPUP: &str = "popup";
/// A tray click this soon after a focus-loss hide is the same gesture: on
/// Windows the click on the icon first takes focus from the popup.
const BLUR_DEBOUNCE: Duration = Duration::from_millis(250);

/// The tray's state, managed by the app.
#[derive(Default)]
pub struct Tray {
    lang: Mutex<&'static str>,
    /// The last state shown: None while the daemon is down.
    shown: Mutex<Option<(Phase, String)>>,
    last_blur_hide: Mutex<Option<Instant>>,
    menu: Mutex<Option<(MenuItem<tauri::Wry>, MenuItem<tauri::Wry>)>>,
}

/// "ru" or "en": the user's choice when set, else the system language if it
/// is Russian, else English.
pub fn lang(pref: &str) -> &'static str {
    match pref {
        "ru" => "ru",
        "en" => "en",
        _ if sys_locale::get_locale().is_some_and(|l| l.to_ascii_lowercase().starts_with("ru")) => "ru",
        _ => "en",
    }
}

fn text(lang: &str, key: &str) -> &'static str {
    let ru = lang == "ru";
    match key {
        "panel" if ru => "Открыть панель",
        "panel" => "Open panel",
        "quit" if ru => "Выйти",
        "quit" => "Quit",
        "down" if ru => "не запущен",
        "down" => "not running",
        _ => "",
    }
}

fn phase_text(lang: &str, p: Phase) -> &'static str {
    match (lang == "ru", p) {
        (true, Phase::Connected) => "Подключено",
        (true, Phase::Connecting) => "Подключаюсь…",
        (true, Phase::Disconnected) => "Отключено",
        (true, Phase::Degraded) => "Нет связи",
        (true, Phase::Error) => "Ошибка",
        (false, Phase::Connected) => "Connected",
        (false, Phase::Connecting) => "Connecting…",
        (false, Phase::Disconnected) => "Disconnected",
        (false, Phase::Degraded) => "Connection lost",
        (false, Phase::Error) => "Error",
    }
}

/// "Zatvor: <state>, <country>"; without a country, "Zatvor: <state>".
pub fn tooltip(lang: &str, state: Option<Phase>, country: &str) -> String {
    let s = state.map_or(text(lang, "down"), |p| phase_text(lang, p));
    if country.is_empty() {
        format!("Zatvor: {s}")
    } else {
        format!("Zatvor: {s}, {country}")
    }
}

/// Creates the tray icon with its menu (Open panel, Quit). A left click
/// toggles the popup.
pub fn build(app: &AppHandle) -> tauri::Result<()> {
    let t = app.state::<Tray>();
    *t.lang.lock().unwrap() = lang("");
    let l = *t.lang.lock().unwrap();
    let panel = MenuItem::with_id(app, "panel", text(l, "panel"), true, None::<&str>)?;
    let quit = MenuItem::with_id(app, "quit", text(l, "quit"), true, None::<&str>)?;
    let menu = Menu::with_items(app, &[&panel, &quit])?;
    *t.menu.lock().unwrap() = Some((panel, quit));
    TrayIconBuilder::with_id(ID)
        .icon(image(app, Phase::Disconnected, ""))
        .tooltip(tooltip(l, None, ""))
        .menu(&menu)
        .show_menu_on_left_click(false)
        .on_menu_event(|app, ev| match ev.id.as_ref() {
            "panel" => crate::show_panel(app),
            "quit" => crate::quit_app(app),
            _ => {}
        })
        .on_tray_icon_event(|tray, ev| {
            if let TrayIconEvent::Click {
                button: MouseButton::Left, button_state: MouseButtonState::Up, rect, ..
            } = ev
            {
                toggle(tray.app_handle(), Some(rect));
            }
        })
        .build(app)?;
    Ok(())
}

/// Shows the daemon's state: Some((phase, country)), or None while it is down.
pub fn show_state(app: &AppHandle, state: Option<(Phase, &str)>) {
    let t = app.state::<Tray>();
    *t.shown.lock().unwrap() = state.map(|(p, c)| (p, c.to_string()));
    refresh(app);
}

/// The state last pushed to the tray, as its English text, and the tooltip
/// shown with it (the self-test reads what the tray was told).
#[cfg(feature = "selftest")]
pub fn shown_text(app: &AppHandle) -> (String, String) {
    let shown = app.state::<Tray>().shown.lock().unwrap().clone();
    let phase = shown.as_ref().map_or("down", |(p, _)| phase_text("en", *p));
    let country = shown.as_ref().map_or("", |s| s.1.as_str());
    (phase.to_string(), tooltip("en", shown.as_ref().map(|s| s.0), country))
}

/// Switches the menu and tooltip to the user's language ("" = system).
pub fn set_lang(app: &AppHandle, pref: &str) {
    let t = app.state::<Tray>();
    let l = lang(pref);
    *t.lang.lock().unwrap() = l;
    if let Some((panel, quit)) = t.menu.lock().unwrap().as_ref() {
        let _ = panel.set_text(text(l, "panel"));
        let _ = quit.set_text(text(l, "quit"));
    }
    refresh(app);
}

fn refresh(app: &AppHandle) {
    let t = app.state::<Tray>();
    let l = *t.lang.lock().unwrap();
    let shown = t.shown.lock().unwrap().clone();
    let Some(tray) = app.tray_by_id(ID) else { return };
    let (phase, country) = shown.as_ref().map_or((Phase::Disconnected, ""), |(p, c)| (*p, c.as_str()));
    let _ = tray.set_icon(Some(image(app, phase, country)));
    let _ = tray.set_tooltip(Some(tooltip(l, shown.as_ref().map(|s| s.0), country)));
}

/// The icon at the primary monitor's scale (rounded up).
fn image(app: &AppHandle, phase: Phase, country: &str) -> Image<'static> {
    let f = app.primary_monitor().ok().flatten().map_or(1.0, |m| m.scale_factor());
    let scale = (f.ceil() as u32).clamp(1, 4);
    let img = icon::render(phase, country, scale);
    Image::new_owned(img.data, img.size, img.size)
}

/// Creates the hidden popup. On macOS it is shown once off-screen, so the
/// first real open does not wait for a cold WebKit (ADR 0005).
pub fn create_popup(app: &AppHandle) -> tauri::Result<()> {
    let w = WebviewWindowBuilder::new(app, POPUP, WebviewUrl::App("popup.html".into()))
        .title("Zatvor")
        .inner_size(place::W, place::H)
        .resizable(false)
        .decorations(false)
        .visible(false)
        .focused(false)
        .skip_taskbar(true)
        .always_on_top(true);
    #[cfg(feature = "selftest")]
    let w = crate::selftest::decorate(w);
    let w = w.build()?;
    let h = app.clone();
    w.on_window_event(move |ev| {
        if let WindowEvent::Focused(false) = ev {
            hide_popup(&h);
            *h.state::<Tray>().last_blur_hide.lock().unwrap() = Some(Instant::now());
        }
    });
    memory_low(&w, true);
    #[cfg(target_os = "macos")]
    {
        let _ = w.set_position(tauri::PhysicalPosition::new(-32000, -32000));
        let _ = w.show();
        std::thread::spawn(move || {
            std::thread::sleep(Duration::from_millis(1500));
            let _ = w.hide();
        });
    }
    Ok(())
}

/// Shows the popup next to the tray icon, or hides it when it is visible.
pub fn toggle(app: &AppHandle, rect: Option<Rect>) {
    let Some(w) = app.get_webview_window(POPUP) else { return };
    if w.is_visible().unwrap_or(false) {
        hide_popup(app);
        return;
    }
    let recent = app.state::<Tray>().last_blur_hide.lock().unwrap().is_some_and(|t| t.elapsed() < BLUR_DEBOUNCE);
    if recent {
        return;
    }
    memory_low(&w, false);
    place::place(&w, rect);
    let _ = w.show();
    let _ = w.set_focus();
}

pub fn hide_popup(app: &AppHandle) {
    if let Some(w) = app.get_webview_window(POPUP) {
        let _ = w.hide();
        memory_low(&w, true);
    }
}

/// WebView2's memory target: Low while the popup is hidden (spec §12 budget).
#[cfg(windows)]
fn memory_low(w: &WebviewWindow, low: bool) {
    use webview2_com::Microsoft::Web::WebView2::Win32::{
        ICoreWebView2_19, COREWEBVIEW2_MEMORY_USAGE_TARGET_LEVEL_LOW, COREWEBVIEW2_MEMORY_USAGE_TARGET_LEVEL_NORMAL,
    };
    use windows::core::Interface;
    let level =
        if low { COREWEBVIEW2_MEMORY_USAGE_TARGET_LEVEL_LOW } else { COREWEBVIEW2_MEMORY_USAGE_TARGET_LEVEL_NORMAL };
    let _ = w.with_webview(move |wv| {
        // SAFETY: COM calls on the webview's own controller, on its thread.
        unsafe {
            if let Ok(core) = wv.controller().CoreWebView2() {
                if let Ok(c19) = core.cast::<ICoreWebView2_19>() {
                    let _ = c19.SetMemoryUsageTargetLevel(level);
                }
            }
        }
    });
}

#[cfg(not(windows))]
fn memory_low(_: &WebviewWindow, _: bool) {}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn tooltip_text() {
        assert_eq!(tooltip("en", Some(Phase::Connected), "NL"), "Zatvor: Connected, NL");
        assert_eq!(tooltip("ru", Some(Phase::Error), "RU"), "Zatvor: Ошибка, RU");
        assert_eq!(tooltip("en", Some(Phase::Connecting), ""), "Zatvor: Connecting…");
        assert_eq!(tooltip("ru", None, ""), "Zatvor: не запущен");
    }

    #[test]
    fn lang_choice_wins_over_the_system() {
        assert_eq!(lang("ru"), "ru");
        assert_eq!(lang("en"), "en");
        assert!(["ru", "en"].contains(&lang("")));
    }
}
