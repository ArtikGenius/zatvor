//! The live UI self-test's hooks (cargo feature `selftest`; never in a release
//! or portable build, only in the MSI that scripts/ci/ui-selftest.ps1 installs
//! on a GitHub runner).
//!
//! Nothing here runs unless the environment variable ZATVOR_SELFTEST_DIR names
//! a directory. The script drops `<id>.cmd` files there (one line: a verb and
//! an argument); the core runs each and answers with `<id>.out` (one JSON
//! object). The pages report what they saw (styles, network requests) through
//! the `selftest_page_report` command, from a script injected into each window
//! by `decorate` (the page's own source is untouched).
//!
//! Verbs: state, status, page, popup-open, popup-hide, panel-open (the tray's
//! "Open panel" path), panel-hide, link <file> (import the share link in the
//! file, then connect: the page's own API calls), disconnect, protection (the
//! protection state), protection-put <file> (save the protection settings in
//! the file, as the panel does), quit (the tray's Quit).

use std::collections::HashMap;
use std::path::{Path, PathBuf};
use std::sync::{Mutex, OnceLock};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use serde_json::{json, Value};
use tauri::{AppHandle, Manager, Runtime, WebviewWindow, WebviewWindowBuilder};

use crate::{tray, Core};

/// Runs in every window before the page: records the page's own checks and
/// sends them to the core. Network requests are anything that is neither the
/// app's own origin nor the Tauri IPC.
const PAGE_SCRIPT: &str = r##"
(function () {
  var ext = [], viol = 0, errs = 0;
  var own = location.origin;
  function isOwn(u) {
    try {
      var o = new URL(u, location.href);
      return o.origin === own || o.host === "ipc.localhost" || o.protocol === "ipc:" || o.protocol === "data:" || o.protocol === "blob:";
    } catch (e) { return false; }
  }
  function note(kind, u) {
    if (isOwn(u)) return;
    try { ext.push(kind + " " + new URL(u, location.href).origin); } catch (e) { ext.push(kind + " ?"); }
  }
  var f = window.fetch;
  if (f) window.fetch = function (r) { note("fetch", typeof r === "string" ? r : (r && r.url) || ""); return f.apply(this, arguments); };
  var xo = XMLHttpRequest.prototype.open;
  XMLHttpRequest.prototype.open = function (m, u) { note("xhr", String(u)); return xo.apply(this, arguments); };
  var WS = window.WebSocket;
  if (WS) window.WebSocket = function (u) { note("websocket", String(u)); return new (Function.prototype.bind.apply(WS, [null].concat([].slice.call(arguments))))(); };
  if (navigator.sendBeacon) { var sb = navigator.sendBeacon.bind(navigator); navigator.sendBeacon = function (u) { note("beacon", String(u)); return sb.apply(null, arguments); }; }
  document.addEventListener("securitypolicyviolation", function () { viol++; });
  window.addEventListener("error", function () { errs++; });
  function send() {
    var seen = ext.slice();
    try { performance.getEntriesByType("resource").forEach(function (e) { if (!isOwn(e.name)) seen.push(e.initiatorType + " " + new URL(e.name).origin); }); } catch (e) {}
    var cs = document.body ? getComputedStyle(document.body) : null;
    var bg = cs ? cs.backgroundColor.replace(/\s/g, "") : "";
    var styled = !!cs && cs.fontFamily.indexOf("Onest") >= 0 && (bg === "rgb(18,27,40)" || bg === "rgb(255,255,255)" || bg === "rgb(244,246,250)");
    var fonts = false;
    try { fonts = document.fonts.check("13px Onest"); } catch (e) {}
    var report = { styles: styled ? "ok" : "missing", background: bg, fontLoaded: fonts, requests: seen, cspViolations: viol, errors: errs, root: !!document.querySelector("#app > *"), sections: sections };
    try { window.__TAURI_INTERNALS__.invoke("selftest_page_report", { report: report }); } catch (e) {}
  }
  // The panel: open every section in turn against the live daemon and note
  // whether it rendered (a heading, no section error), so a section that
  // renders nothing with real daemon data fails the selftest (stage 2
  // acceptance: Программы, Разрешённые адреса and Сети rendered nothing).
  var sections = null, sweeping = false;
  function sweep() {
    var links = [].slice.call(document.querySelectorAll("nav a[href^='#']"));
    if (sweeping || links.length === 0 || document.visibilityState !== "visible" || !document.querySelector(".shell[data-daemon='up']")) return;
    sweeping = true;
    var out = [], start = location.hash || "#overview", i = 0;
    function next() {
      if (i > 0) {
        var main = document.querySelector(".shell main");
        out.push({ section: links[i - 1].getAttribute("href").slice(1), heading: !!(main && main.querySelector("h1")), sectionError: !!document.querySelector("#section-error"), empty: !main || main.children.length === 0, errors: errs });
      }
      if (i === links.length) { location.hash = start; sections = out; sweeping = false; send(); return; }
      location.hash = links[i].getAttribute("href");
      i++;
      setTimeout(next, 800);
    }
    next();
  }
  window.addEventListener("load", function () { setTimeout(send, 2000); setTimeout(send, 8000); setTimeout(sweep, 3000); });
  document.addEventListener("visibilitychange", function () { if (document.visibilityState === "visible") setTimeout(sweep, 1500); });
})();
"##;

fn reports() -> &'static Mutex<HashMap<String, Value>> {
    static R: OnceLock<Mutex<HashMap<String, Value>>> = OnceLock::new();
    R.get_or_init(Default::default)
}

/// What a window's injected script found (called by that script only).
#[tauri::command]
pub fn selftest_page_report(window: WebviewWindow, report: Value) {
    reports().lock().unwrap_or_else(|e| e.into_inner()).insert(window.label().to_string(), report);
}

/// Adds the report script to a window about to be built.
pub fn decorate<'a, R: Runtime, M: Manager<R>>(b: WebviewWindowBuilder<'a, R, M>) -> WebviewWindowBuilder<'a, R, M> {
    if control_dir().is_some() {
        b.initialization_script(PAGE_SCRIPT)
    } else {
        b
    }
}

fn control_dir() -> Option<PathBuf> {
    std::env::var_os("ZATVOR_SELFTEST_DIR").filter(|v| !v.is_empty()).map(PathBuf::from)
}

/// A command line of a .cmd file.
#[derive(Debug, PartialEq)]
enum Cmd {
    State,
    Status,
    Page,
    PopupOpen,
    PopupHide,
    PanelOpen,
    PanelHide,
    Link(PathBuf),
    Disconnect,
    Protection,
    ProtectionPut(PathBuf),
    Quit,
}

fn parse(line: &str) -> Option<Cmd> {
    let line = line.trim();
    let (verb, arg) = line.split_once(' ').map_or((line, ""), |(v, a)| (v, a.trim()));
    Some(match (verb, arg) {
        ("state", "") => Cmd::State,
        ("status", "") => Cmd::Status,
        ("page", "") => Cmd::Page,
        ("popup-open", "") => Cmd::PopupOpen,
        ("popup-hide", "") => Cmd::PopupHide,
        ("panel-open", "") => Cmd::PanelOpen,
        ("panel-hide", "") => Cmd::PanelHide,
        ("quit", "") => Cmd::Quit,
        ("disconnect", "") => Cmd::Disconnect,
        ("protection", "") => Cmd::Protection,
        ("link", f) if !f.is_empty() => Cmd::Link(PathBuf::from(f)),
        ("protection-put", f) if !f.is_empty() => Cmd::ProtectionPut(PathBuf::from(f)),
        _ => return None,
    })
}

fn unix_ns() -> u128 {
    SystemTime::now().duration_since(UNIX_EPOCH).map_or(0, |d| d.as_nanos())
}

fn visible(app: &AppHandle, label: &str) -> bool {
    app.get_webview_window(label).is_some_and(|w| w.is_visible().unwrap_or(false))
}

/// Starts the control loop when ZATVOR_SELFTEST_DIR is set.
pub fn start(app: AppHandle) {
    let Some(dir) = control_dir() else { return };
    std::thread::spawn(move || loop {
        let mut cmds: Vec<PathBuf> = std::fs::read_dir(&dir)
            .map(|rd| rd.flatten().map(|e| e.path()).filter(|p| p.extension().is_some_and(|x| x == "cmd")).collect())
            .unwrap_or_default();
        cmds.sort();
        for p in cmds {
            let Ok(line) = std::fs::read_to_string(&p) else { continue };
            let _ = std::fs::remove_file(&p);
            let out = match parse(&line) {
                Some(Cmd::Quit) => {
                    answer(&p, &json!({"ok": true}));
                    crate::quit_app(&app);
                    continue;
                }
                Some(c) => run(&app, c),
                None => json!({"ok": false, "error": "unknown command"}),
            };
            answer(&p, &out);
        }
        std::thread::sleep(Duration::from_millis(10));
    });
}

fn answer(cmd: &Path, out: &Value) {
    let tmp = cmd.with_extension("tmp");
    if std::fs::write(&tmp, out.to_string()).is_ok() {
        let _ = std::fs::rename(&tmp, cmd.with_extension("out"));
    }
}

fn run(app: &AppHandle, c: Cmd) -> Value {
    let core = app.state::<Core>().inner().clone();
    match c {
        Cmd::State => {
            let (phase, tooltip) = tray::shown_text(app);
            json!({"ok": true, "popupVisible": visible(app, "popup"), "panelVisible": visible(app, "panel"), "tray": phase, "tooltip": tooltip})
        }
        Cmd::Status => match core.call("GET", "status", None) {
            Ok(s) => json!({"ok": true, "phase": s["phase"]}),
            Err(e) => json!({"ok": false, "code": e["code"]}),
        },
        Cmd::Page => {
            let r = reports().lock().unwrap_or_else(|e| e.into_inner());
            json!({"ok": true, "pages": *r})
        }
        Cmd::PopupOpen => {
            // The same call as a click on the tray icon with the popup hidden.
            let t0 = unix_ns();
            tray::toggle(app, None);
            json!({"ok": true, "t0UnixNs": t0.to_string(), "popupVisible": visible(app, "popup")})
        }
        Cmd::PopupHide => {
            tray::hide_popup(app);
            json!({"ok": true})
        }
        Cmd::PanelOpen => {
            // The tray menu's "Open panel" handler.
            crate::show_panel(app);
            json!({"ok": true, "panelVisible": visible(app, "panel")})
        }
        Cmd::PanelHide => {
            if let Some(w) = app.get_webview_window("panel") {
                let _ = w.hide();
            }
            json!({"ok": true})
        }
        Cmd::Link(file) => connect_link(&core, &file),
        Cmd::Disconnect => match core.call("POST", "disconnect", None) {
            Ok(s) => json!({"ok": true, "phase": s["phase"]}),
            Err(e) => json!({"ok": false, "code": e["code"]}),
        },
        Cmd::Protection => match core.call("GET", "protection", None) {
            Ok(v) => json!({"ok": true, "view": v}),
            Err(e) => json!({"ok": false, "code": e["code"]}),
        },
        Cmd::ProtectionPut(file) => put_protection(&core, &file),
        // answered first by the loop, which then quits
        Cmd::Quit => json!({"ok": true}),
    }
}

/// Imports the share link in file (then deletes it) and connects the first
/// profile: the calls the page makes through api_send. Answers codes only.
fn connect_link(core: &Core, file: &Path) -> Value {
    let Ok(text) = std::fs::read_to_string(file) else { return json!({"ok": false, "step": "read"}) };
    let _ = std::fs::remove_file(file);
    if let Err(e) = core.call("POST", "import", Some(&json!({"text": text.trim()}))) {
        return json!({"ok": false, "step": "import", "code": e["code"]});
    }
    let id = match core.call("GET", "profiles", None) {
        Ok(p) => p["profiles"][0]["id"].as_str().map(str::to_string),
        Err(e) => return json!({"ok": false, "step": "profiles", "code": e["code"]}),
    };
    let Some(id) = id else { return json!({"ok": false, "step": "profiles", "code": "none"}) };
    match core.call("POST", "connect", Some(&json!({"profile": id}))) {
        Ok(s) => json!({"ok": true, "phase": s["phase"]}),
        Err(e) => json!({"ok": false, "step": "connect", "code": e["code"]}),
    }
}

/// Saves the protection settings in file (JSON, then deleted) with the
/// panel's call. Answers the state's group count, or the error code.
fn put_protection(core: &Core, file: &Path) -> Value {
    let body = std::fs::read_to_string(file).ok().and_then(|t| serde_json::from_str::<Value>(&t).ok());
    let _ = std::fs::remove_file(file);
    let Some(body) = body else { return json!({"ok": false, "step": "read"}) };
    match core.call("PUT", "protection", Some(&body)) {
        Ok(v) => json!({"ok": true, "groups": v["groups"].as_array().map_or(0, Vec::len)}),
        Err(e) => json!({"ok": false, "step": "put", "code": e["code"]}),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn command_lines() {
        assert_eq!(parse("state\n"), Some(Cmd::State));
        assert_eq!(parse(" popup-open "), Some(Cmd::PopupOpen));
        assert_eq!(parse("panel-open"), Some(Cmd::PanelOpen));
        assert_eq!(parse("link C:\\t\\a b.txt"), Some(Cmd::Link(PathBuf::from("C:\\t\\a b.txt"))));
        assert_eq!(parse("quit"), Some(Cmd::Quit));
        assert_eq!(parse("disconnect"), Some(Cmd::Disconnect));
        assert_eq!(parse("protection"), Some(Cmd::Protection));
        assert_eq!(parse("protection-put C:\\t\\p.json"), Some(Cmd::ProtectionPut(PathBuf::from("C:\\t\\p.json"))));
        for bad in
            ["", "link", "state x", "rm -rf", "popup-open now", "protection-put", "protection x", "disconnect now"]
        {
            assert_eq!(parse(bad), None, "{bad:?}");
        }
    }

    #[test]
    fn page_script_makes_no_style_writes() {
        // The CI check greps ui/src only; keep the injected script as clean.
        assert!(!PAGE_SCRIPT.contains(".style."));
    }
}
