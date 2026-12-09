//! zatvor-ui: the tray popup and the panel. The Rust core is the only UI code
//! that talks to zatvord; the page calls the commands below and gets API
//! bodies and daemon:* events, never the token (ADR 0009).
//!
//! Flags: --safe (passed on to a zatvord it starts), --data-dir <base>
//! (the daemon's data directory), --autostart (started at login: exits when
//! startAtLogin is false, without starting the daemon, and opens no window).

#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod api;
mod daemon;
mod icon;
mod place;
#[cfg(feature = "selftest")]
mod selftest;
mod tray;

use std::io::Read;
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;

use serde_json::Value;
use tauri::{AppHandle, Emitter, Manager, RunEvent, State, WebviewUrl, WebviewWindowBuilder};
use tauri_plugin_dialog::DialogExt;
use tauri_plugin_notification::NotificationExt;

use api::{error, BAD_REQUEST, FILE_TOO_LARGE, FILE_UNREADABLE, INTERNAL};
use daemon::{Daemon, Sink};

/// The API's request body limit (internal/api MaxBody).
const MAX_BODY: usize = 64 << 10;
/// Room in an import request for everything but the text ({"text":…,} and
/// the ua and subscription fields the page may add).
const ENVELOPE: usize = 1 << 10;
/// The largest file pick_file reads: its text, as a JSON string (two quotes
/// included), must leave ENVELOPE free in MAX_BODY.
const MAX_PICK: usize = MAX_BODY - ENVELOPE - 2;

#[derive(Debug, Default, PartialEq)]
struct Args {
    safe: bool,
    autostart: bool,
    data_dir: Option<PathBuf>,
}

fn parse_args(mut it: impl Iterator<Item = String>) -> Args {
    let mut a = Args::default();
    while let Some(s) = it.next() {
        match s.as_str() {
            "--safe" => a.safe = true,
            "--autostart" => a.autostart = true,
            "--data-dir" => a.data_dir = it.next().map(PathBuf::from),
            _ => {
                if let Some(d) = s.strip_prefix("--data-dir=") {
                    a.data_dir = Some(PathBuf::from(d));
                }
            }
        }
    }
    a
}

type Core = Arc<Daemon>;

/// Runs blocking work (HTTP, dialogs, files) off the async runtime's threads.
async fn blocking<T: Send + 'static>(f: impl FnOnce() -> Result<T, Value> + Send + 'static) -> Result<T, Value> {
    tauri::async_runtime::spawn_blocking(f).await.unwrap_or_else(|_| Err(error(INTERNAL, "the task failed")))
}

/// GET /v1/<path>: the API's body, or its {code, message}.
#[tauri::command]
async fn api_get(core: State<'_, Core>, path: String) -> Result<Value, Value> {
    let d = core.inner().clone();
    blocking(move || d.call("GET", &path, None)).await
}

/// POST, PUT, PATCH or DELETE /v1/<path> with an optional JSON body.
#[tauri::command]
async fn api_send(
    app: AppHandle,
    core: State<'_, Core>,
    method: String,
    path: String,
    body: Option<Value>,
) -> Result<Value, Value> {
    if !matches!(method.as_str(), "POST" | "PUT" | "PATCH" | "DELETE") {
        return Err(error(BAD_REQUEST, "bad method"));
    }
    let d = core.inner().clone();
    let sink = AppSink::new(app);
    blocking(move || {
        let res = d.call(&method, &path, body.as_ref());
        announce_settings(&sink, &method, &path, &res, || d.call("GET", "settings", None));
        res
    })
    .await
}

/// The event every window listens to for a settings change made through any
/// window, so no window keeps (or writes back) a stale copy.
const SETTINGS_EVENT: &str = "ui:settings";

/// After a call that changed the settings succeeded (PUT settings, or
/// POST devtools, which changes devTools, or a protection change that writes
/// the protection configuration), sends the new settings to every window. A
/// failed call, or any other call, announces nothing.
fn announce_settings(
    sink: &dyn Sink,
    method: &str,
    path: &str,
    res: &Result<Value, Value>,
    reread: impl FnOnce() -> Result<Value, Value>,
) {
    let new = match (method, path, res) {
        ("PUT", "settings", Ok(saved)) => saved.clone(),
        ("POST", "devtools" | "protection/undo", Ok(_)) | ("PUT", "protection", Ok(_)) => match reread() {
            Ok(s) => s,
            Err(_) => return,
        },
        _ => return,
    };
    sink.emit(SETTINGS_EVENT, new);
}

/// Starts zatvord if it is not running (the page's "Start" button) and
/// returns its status.
#[tauri::command]
async fn start_daemon(core: State<'_, Core>) -> Result<Value, Value> {
    let d = core.inner().clone();
    blocking(move || {
        d.ensure()?;
        d.wake(); // the event stream looks for the new daemon now, not after its back-off
        d.call("GET", "status", None)
    })
    .await
}

/// Whether the start-at-login switch has anything to act on: the MSI writes
/// the HKLM Run value that Windows starts at sign-in, the portable zip does
/// not. Other systems have no such entry.
#[tauri::command]
fn autostart_supported() -> bool {
    run_value_present()
}

#[cfg(target_os = "windows")]
fn run_value_present() -> bool {
    use windows_sys::Win32::System::Registry::{RegGetValueW, HKEY_LOCAL_MACHINE, RRF_RT_REG_SZ};
    let wide = |s: &str| s.encode_utf16().chain(std::iter::once(0)).collect::<Vec<u16>>();
    let (key, name) = (wide(r"Software\Microsoft\Windows\CurrentVersion\Run"), wide("Zatvor"));
    // SAFETY: both strings are NUL-terminated and outlive the call; no data is asked for, only the status.
    let status = unsafe {
        RegGetValueW(
            HKEY_LOCAL_MACHINE,
            key.as_ptr(),
            name.as_ptr(),
            RRF_RT_REG_SZ,
            std::ptr::null_mut(),
            std::ptr::null_mut(),
            std::ptr::null_mut(),
        )
    };
    status == 0
}

#[cfg(not(target_os = "windows"))]
fn run_value_present() -> bool {
    false
}

#[tauri::command]
async fn open_panel(app: AppHandle) -> Result<(), Value> {
    show_panel(&app);
    Ok(())
}

#[tauri::command]
fn hide_popup(app: AppHandle) {
    tray::hide_popup(&app);
}

/// Asks where to save the diagnostics zip and streams GET /v1/diag there.
/// Returns the path, or null when the user cancelled.
#[tauri::command]
async fn save_diag(app: AppHandle, core: State<'_, Core>) -> Result<Option<String>, Value> {
    let d = core.inner().clone();
    blocking(move || {
        let Some(dest) = app
            .dialog()
            .file()
            .set_file_name("zatvor-diagnostics.zip")
            .add_filter("Zip", &["zip"])
            .blocking_save_file()
            .and_then(|p| p.into_path().ok())
        else {
            return Ok(None);
        };
        d.download("diag", &dest)?;
        Ok(Some(dest.display().to_string()))
    })
    .await
}

/// The text of a file the user picks, for import: at most what fits in one
/// API request body (file_too_large otherwise); null when the user cancelled.
#[tauri::command]
async fn pick_file(app: AppHandle) -> Result<Option<String>, Value> {
    blocking(move || {
        let Some(path) = app.dialog().file().blocking_pick_file().and_then(|p| p.into_path().ok()) else {
            return Ok(None);
        };
        read_text(&path).map(Some)
    })
    .await
}

/// The path of a program the user picks for a protection rule; null when the
/// user cancelled. Only the path leaves the dialog: the file is not read.
#[tauri::command]
async fn pick_path(app: AppHandle) -> Result<Option<String>, Value> {
    blocking(move || {
        let picked = app.dialog().file().add_filter("exe", &["exe"]).blocking_pick_file();
        Ok(picked.and_then(|p| p.into_path().ok()).map(|p| p.display().to_string()))
    })
    .await
}

/// Whether url may be handed to the system browser: https only, one line,
/// no spaces and no quote (a provider's support link is data from outside).
fn is_https_url(url: &str) -> bool {
    url.len() > "https://".len()
        && url.len() <= 2048
        && url.starts_with("https://")
        && !url.chars().any(|c| c.is_control() || c.is_whitespace() || c == '"')
}

/// Opens an https link in the system browser. On Windows through ShellExecuteW
/// with the "open" verb: the URL is a parameter, never a command line that a
/// program (explorer.exe has its own comma and slash switches) could parse.
#[cfg(target_os = "windows")]
fn open_in_browser(url: &str) -> bool {
    use windows_sys::Win32::UI::Shell::ShellExecuteW;
    use windows_sys::Win32::UI::WindowsAndMessaging::SW_SHOWNORMAL;
    let wide = |s: &str| s.encode_utf16().chain(std::iter::once(0)).collect::<Vec<u16>>();
    let (verb, target) = (wide("open"), wide(url));
    // SAFETY: both strings are NUL-terminated and outlive the call; no window, parameters or directory.
    let r = unsafe {
        ShellExecuteW(
            std::ptr::null_mut(),
            verb.as_ptr(),
            target.as_ptr(),
            std::ptr::null(),
            std::ptr::null(),
            SW_SHOWNORMAL,
        )
    };
    r as isize > 32 // the documented success threshold
}

#[cfg(not(target_os = "windows"))]
fn open_in_browser(url: &str) -> bool {
    #[cfg(target_os = "macos")]
    let opener = "open";
    #[cfg(not(target_os = "macos"))]
    let opener = "xdg-open";
    std::process::Command::new(opener).arg(url).spawn().is_ok()
}

#[tauri::command]
fn open_url(url: String) -> Result<(), Value> {
    if !is_https_url(&url) {
        return Err(error(BAD_REQUEST, "only https links can be opened"));
    }
    if open_in_browser(&url) {
        Ok(())
    } else {
        Err(error(INTERNAL, "could not open the system browser"))
    }
}

fn read_text(path: &std::path::Path) -> Result<String, Value> {
    let unreadable = || error(FILE_UNREADABLE, "could not read the file");
    let too_large = || error(FILE_TOO_LARGE, "the file does not fit in an import request");
    let mut buf = Vec::new();
    std::fs::File::open(path)
        .and_then(|f| f.take(MAX_PICK as u64 + 1).read_to_end(&mut buf))
        .map_err(|_| unreadable())?;
    if buf.len() > MAX_PICK {
        return Err(too_large());
    }
    let text = String::from_utf8(buf).map_err(|_| unreadable())?;
    let text = text.strip_prefix('\u{feff}').map(str::to_string).unwrap_or(text);
    // JSON escaping can grow the text (control characters six-fold).
    if Value::String(text.clone()).to_string().len() > MAX_PICK + 2 {
        return Err(too_large());
    }
    Ok(text)
}

/// Asks the daemon to quit (it reverts what it changed), then exits.
#[tauri::command]
async fn quit(app: AppHandle, core: State<'_, Core>) -> Result<(), Value> {
    let d = core.inner().clone();
    let _ = blocking(move || d.call("POST", "quit", None)).await;
    app.exit(0);
    Ok(())
}

/// The tray menu's Quit.
pub fn quit_app(app: &AppHandle) {
    let (app, d) = (app.clone(), app.state::<Core>().inner().clone());
    std::thread::spawn(move || {
        let _ = d.call("POST", "quit", None);
        app.exit(0);
    });
}

/// Shows the panel window, creating it on first use; hides the popup.
pub fn show_panel(app: &AppHandle) {
    tray::hide_popup(app);
    if let Some(w) = app.get_webview_window("panel") {
        let _ = w.unminimize();
        let _ = w.show();
        let _ = w.set_focus();
        return;
    }
    let b = WebviewWindowBuilder::new(app, "panel", WebviewUrl::App("panel.html".into()))
        .title("Zatvor")
        .inner_size(place::PANEL_W, place::PANEL_H)
        .min_inner_size(place::PANEL_MIN_W, place::PANEL_MIN_H)
        // Hidden until it is sized to its screen: 1040×720 does not fit a
        // 1080p screen at 150% (1280×~690 logical) and opened past its edge.
        .visible(false)
        // The page takes a dropped file itself (the import box); Tauri's own
        // handler would swallow the drop on Windows.
        .disable_drag_drop_handler();
    #[cfg(feature = "selftest")]
    let b = selftest::decorate(b);
    if let Ok(w) = b.build() {
        place::fit_panel(&w);
        let _ = w.show();
        let _ = w.set_focus();
    }
}

/// Whether any group of a protection view is held (state "suspect"): frozen, or
/// with its network cut (isolation "cut"), which also needs the user's eye.
fn any_frozen(view: &Value) -> bool {
    view["groups"].as_array().is_some_and(|gs| gs.iter().any(|g| g["state"] == "suspect"))
}

/// What the core does with a notice from the daemon.
#[derive(Debug, PartialEq, Eq)]
enum NoticePlan {
    /// The live build: an OS notification, silent when the notice is quiet.
    Native { silent: bool },
    /// The portable (safe-only) build has no notification identity: the page
    /// shows the text as its toast, and a loud notice opens the popup so it is seen.
    Popup,
    /// Portable and quiet: the toast waits in the page for whenever the popup is opened.
    Toast,
}

fn notice_plan(live: bool, quiet: bool) -> NoticePlan {
    match (live, quiet) {
        (true, silent) => NoticePlan::Native { silent },
        (false, false) => NoticePlan::Popup,
        (false, true) => NoticePlan::Toast,
    }
}

/// The notice text in the tray's language; the other language, then nothing.
fn notice_text(data: &Value, lang: &str) -> String {
    let other = if lang == "ru" { "en" } else { "ru" };
    [lang, other].iter().find_map(|l| data["text"][*l].as_str().filter(|s| !s.is_empty())).unwrap_or("").to_string()
}

/// Forwards the daemon's events to the page and the tray.
struct AppSink {
    app: AppHandle,
    /// The daemon is a live (not safe-only) build: OS notifications have an identity. False until the first state says so.
    live: AtomicBool,
}

impl AppSink {
    fn new(app: AppHandle) -> AppSink {
        AppSink { app, live: AtomicBool::new(false) }
    }

    fn notify(&self, data: &Value) {
        let quiet = data["quiet"].as_bool().unwrap_or(false);
        match notice_plan(self.live.load(Ordering::SeqCst), quiet) {
            NoticePlan::Native { silent } => {
                let text = notice_text(data, tray::current_lang(&self.app));
                if text.is_empty() {
                    return;
                }
                let b = self.app.notification().builder().title("Zatvor").body(text);
                // Windows toasts are silent unless a sound is named.
                let _ = if silent { b } else { b.sound("Default") }.show();
            }
            NoticePlan::Popup => tray::show_popup(&self.app),
            NoticePlan::Toast => {}
        }
    }
}

impl Sink for AppSink {
    fn emit(&self, event: &str, data: Value) {
        let app = &self.app;
        match event {
            "daemon:protection" => {
                if tray::set_frozen(app, any_frozen(&data)) {
                    tray::show_popup(app);
                }
            }
            "daemon:notify" => self.notify(&data),
            "daemon:state" => {
                self.live.store(data["safe"] == false, Ordering::SeqCst);
                let phase = icon::Phase::from_api(data["phase"].as_str().unwrap_or(""));
                tray::show_state(app, Some((phase, data["country"].as_str().unwrap_or(""))));
            }
            "daemon:down" => tray::show_state(app, None),
            SETTINGS_EVENT => tray::set_lang(app, data["ui"]["lang"].as_str().unwrap_or("")),
            _ => {}
        }
        let _ = app.emit(event, data);
    }

    fn show(&self) {
        show_panel(&self.app);
    }

    fn exit(&self) {
        self.app.exit(0);
    }
}

/// Zatvor was started again while this UI runs: show the panel and, unless
/// it is the start at login, start the daemon if it is not running (it was
/// stopped with `zatvor quit` or killed), as a first start would.
fn second_launch(app: &AppHandle, argv: &[String]) {
    show_panel(app);
    if argv.iter().any(|a| a == "--autostart") {
        return;
    }
    let d = app.state::<Core>().inner().clone();
    std::thread::spawn(move || {
        if d.ensure().is_ok() {
            d.wake(); // the event stream finds the daemon now, not after its back-off
        }
    });
}

/// Starts the daemon if needed, applies --autostart and the tray language,
/// then follows the event stream for the rest of the run.
fn run_core(app: AppHandle, d: Core, args: Args) {
    // At login with start-at-login off, exit before anything starts: a
    // daemon start would re-apply dev tools and update subscriptions.
    if args.autostart && !d.start_at_login() {
        app.exit(0);
        return;
    }
    if d.ensure().is_ok() {
        if let Ok(settings) = d.call("GET", "settings", None) {
            tray::set_lang(&app, settings["ui"]["lang"].as_str().unwrap_or(""));
        }
    }
    if !args.autostart {
        show_panel(&app);
    }
    let napper = d.clone();
    d.watch(&AppSink::new(app), &move |t| napper.nap(t));
}

fn main() {
    let args = parse_args(std::env::args().skip(1));
    let base = args
        .data_dir
        .clone()
        .or_else(|| daemon::default_base(std::env::consts::OS, |k| std::env::var_os(k)))
        .unwrap_or_default();
    let core: Core = Arc::new(Daemon::new(daemon::run_dir(&base), daemon::spawner(args.safe, args.data_dir.clone())));

    let builder = tauri::Builder::default()
        .plugin(tauri_plugin_single_instance::init(|app, argv, _cwd| second_launch(app, &argv)))
        .plugin(tauri_plugin_dialog::init())
        .plugin(tauri_plugin_notification::init())
        .manage(core.clone())
        .manage(tray::Tray::default());
    #[cfg(not(feature = "selftest"))]
    let builder = builder.invoke_handler(tauri::generate_handler![
        api_get,
        api_send,
        start_daemon,
        autostart_supported,
        open_panel,
        hide_popup,
        save_diag,
        pick_file,
        pick_path,
        open_url,
        quit
    ]);
    #[cfg(feature = "selftest")]
    let builder = builder.invoke_handler(tauri::generate_handler![
        api_get,
        api_send,
        start_daemon,
        autostart_supported,
        open_panel,
        hide_popup,
        save_diag,
        pick_file,
        pick_path,
        open_url,
        quit,
        selftest::selftest_page_report
    ]);
    let app = builder
        .setup(move |app| {
            #[cfg(target_os = "macos")]
            app.set_activation_policy(tauri::ActivationPolicy::Accessory);
            tray::create_popup(app.handle())?;
            tray::build(app.handle())?;
            let h = app.handle().clone();
            #[cfg(feature = "selftest")]
            selftest::start(h.clone());
            std::thread::spawn(move || run_core(h, core, args));
            Ok(())
        })
        .build(tauri::generate_context!())
        .expect("tauri build");
    app.run(|_, ev| {
        // Closing the panel must not end the app: it lives in the tray.
        if let RunEvent::ExitRequested { code: None, api, .. } = ev {
            api.prevent_exit();
        }
    });
}

#[cfg(test)]
mod tests {
    use super::*;

    use std::sync::Mutex;

    #[derive(Default)]
    struct Rec(Mutex<Vec<(String, Value)>>);

    impl Sink for Rec {
        fn emit(&self, event: &str, data: Value) {
            self.0.lock().unwrap().push((event.to_string(), data));
        }
        fn show(&self) {}
        fn exit(&self) {}
    }

    fn settings(theme: &str) -> Value {
        serde_json::json!({"devTools": false, "ui": {"lang": "", "theme": theme}})
    }

    #[test]
    fn a_saved_settings_put_is_announced_with_the_saved_settings() {
        let rec = Rec::default();
        let saved = settings("light");
        announce_settings(&rec, "PUT", "settings", &Ok(saved.clone()), || {
            panic!("the PUT already answered with the settings")
        });
        assert_eq!(*rec.0.lock().unwrap(), vec![("ui:settings".to_string(), saved)]);
    }

    #[test]
    fn a_devtools_switch_is_announced_with_the_settings_read_after_it() {
        let rec = Rec::default();
        let reread = settings("dark");
        let r = reread.clone();
        announce_settings(&rec, "POST", "devtools", &Ok(serde_json::json!({"targets": []})), move || Ok(r));
        assert_eq!(*rec.0.lock().unwrap(), vec![("ui:settings".to_string(), reread)]);
    }

    #[test]
    fn nothing_is_announced_for_a_failure_or_another_call() {
        let rec = Rec::default();
        let bad: Result<Value, Value> = Err(error(BAD_REQUEST, "no"));
        announce_settings(&rec, "PUT", "settings", &bad, || panic!("no read after a failure"));
        announce_settings(&rec, "POST", "devtools", &bad, || panic!("no read after a failure"));
        announce_settings(&rec, "POST", "connect", &Ok(settings("dark")), || panic!("not a settings call"));
        announce_settings(&rec, "PATCH", "subscriptions/s1", &Ok(settings("dark")), || panic!("not a settings call"));
        announce_settings(&rec, "POST", "devtools", &Ok(serde_json::json!({})), || Err(error(BAD_REQUEST, "gone")));
        assert!(rec.0.lock().unwrap().is_empty());
    }

    #[test]
    fn a_protection_change_announces_the_settings_it_wrote() {
        let rec = Rec::default();
        let reread = settings("dark");
        for (method, path) in [("PUT", "protection"), ("POST", "protection/undo")] {
            let r = reread.clone();
            announce_settings(&rec, method, path, &Ok(serde_json::json!({})), move || Ok(r));
        }
        // Pause, resume, close and keep change nothing that is saved.
        for path in ["protection/pause", "protection/resume", "protection/close", "protection/keep"] {
            announce_settings(&rec, "POST", path, &Ok(serde_json::json!({})), || panic!("not saved: {path}"));
        }
        assert_eq!(rec.0.lock().unwrap().len(), 2);
    }

    #[test]
    fn any_frozen_group() {
        let v = |states: &[&str]| serde_json::json!({"groups": states.iter().map(|s| serde_json::json!({"state": s})).collect::<Vec<_>>()});
        assert!(any_frozen(&v(&["ok", "suspect"])));
        assert!(!any_frozen(&v(&["ok", "paused", "closed", "checking"])));
        // A group whose network is cut and nothing frozen is still "suspect".
        let cut = serde_json::json!({"groups": [{"state": "suspect", "isolation": "cut", "level": "cut"}]});
        assert!(any_frozen(&cut));
        assert!(!any_frozen(&v(&[])));
        assert!(!any_frozen(&serde_json::json!({})));
        assert!(!any_frozen(&Value::Null));
    }

    #[test]
    fn notices_by_build() {
        // Live: an OS notification, silent when quiet.
        assert_eq!(notice_plan(true, false), NoticePlan::Native { silent: false });
        assert_eq!(notice_plan(true, true), NoticePlan::Native { silent: true });
        // Portable: the page's toast; only a loud notice opens the popup.
        assert_eq!(notice_plan(false, false), NoticePlan::Popup);
        assert_eq!(notice_plan(false, true), NoticePlan::Toast);
    }

    #[test]
    fn notice_text_in_the_tray_language() {
        let n = serde_json::json!({"text": {"ru": "Привет", "en": "Hello"}});
        assert_eq!(notice_text(&n, "ru"), "Привет");
        assert_eq!(notice_text(&n, "en"), "Hello");
        let only_en = serde_json::json!({"text": {"ru": "", "en": "Hello"}});
        assert_eq!(notice_text(&only_en, "ru"), "Hello");
        assert_eq!(notice_text(&serde_json::json!({}), "ru"), "");
    }

    fn args(s: &[&str]) -> Args {
        parse_args(s.iter().map(|s| s.to_string()))
    }

    #[test]
    fn flags() {
        assert_eq!(args(&[]), Args::default());
        assert_eq!(
            args(&["--safe", "--autostart", "--data-dir", "/d"]),
            Args { safe: true, autostart: true, data_dir: Some("/d".into()) }
        );
        assert_eq!(args(&["--data-dir=/e", "--junk"]).data_dir, Some("/e".into()));
    }

    #[test]
    fn only_https_links_open() {
        assert!(is_https_url("https://support.example.test/chat?a=1&b=2"));
        // a comma is a legal URL character; ShellExecuteW takes the URL as one parameter
        assert!(is_https_url("https://example.test/a,b"));
        for bad in [
            "",
            "https://",
            "http://example.test",
            "file:///etc/passwd",
            "javascript:alert(1)",
            "HTTPS://example.test",
            " https://example.test",
            "https://exa mple.test",
            "https://example.test/\nx",
            "ms-msdt:https://example.test",
            "-https://example.test",
            "https://example.test/\" /select,C:\\Windows\\System32\\calc.exe",
            "https://example.test/\"",
        ] {
            assert!(!is_https_url(bad), "{bad:?}");
        }
        assert!(!is_https_url(&format!("https://{}", "a".repeat(2048))));
    }

    #[test]
    fn picked_file_text() {
        let dir = api::fake::tempdir("pick");
        let p = dir.join("a.txt");
        std::fs::write(&p, "\u{feff}vless://x").unwrap();
        assert_eq!(read_text(&p).unwrap(), "vless://x");
        std::fs::write(&p, [0xff, 0xfe, 0x00]).unwrap();
        assert_eq!(read_text(&p).unwrap_err()["code"], FILE_UNREADABLE);
        // The import request ({"text": ...} plus the page's other fields)
        // must fit the API's 64 KiB body limit.
        std::fs::write(&p, vec![b'a'; MAX_PICK]).unwrap();
        assert_eq!(read_text(&p).unwrap().len(), MAX_PICK);
        let body = serde_json::json!({"text": read_text(&p).unwrap(), "ua": "x".repeat(200), "subscription": "s"});
        assert!(body.to_string().len() <= 64 << 10);
        std::fs::write(&p, vec![b'a'; MAX_PICK + 1]).unwrap();
        assert_eq!(read_text(&p).unwrap_err()["code"], FILE_TOO_LARGE);
        std::fs::write(&p, vec![b'a'; 1 << 20]).unwrap();
        assert_eq!(read_text(&p).unwrap_err()["code"], FILE_TOO_LARGE);
        // short on disk, but JSON escaping makes it too large
        std::fs::write(&p, vec![b'\x01'; MAX_PICK / 2]).unwrap();
        assert_eq!(read_text(&p).unwrap_err()["code"], FILE_TOO_LARGE);
        assert_eq!(read_text(&dir.join("none")).unwrap_err()["code"], FILE_UNREADABLE);
    }
}
