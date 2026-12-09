//! zatvord as the UI sees it: where its files are, whether the one named in
//! Run/api.json is ours to talk to, starting it once, and following its event
//! stream with reconnects.
//!
//! The token goes only to a daemon whose discovery file is consistent, whose
//! pid is alive, and only first in one authenticated GET /v1/status; a
//! port that took that request but did not answer it with 200 and JSON
//! never gets the token again.

use std::collections::HashSet;
use std::ffi::OsString;
use std::io::{self, BufReader, Read};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::{Condvar, Mutex};
use std::time::{Duration, Instant};

use serde_json::{json, Value};

use crate::api::{self, Backoff, Client, Conn, Discovery, Fail, Probe};

/// The per-user data directory, as Go's appdir.Default resolves it:
/// %LOCALAPPDATA%\Zatvor on Windows, ~/Library/Application Support/Zatvor
/// on macOS, $XDG_DATA_HOME/zatvor (default ~/.local/share/zatvor)
/// elsewhere. env looks up a variable; empty values count as unset.
pub fn default_base(os: &str, env: impl Fn(&str) -> Option<OsString>) -> Option<PathBuf> {
    let get = |k: &str| env(k).filter(|v| !v.is_empty()).map(PathBuf::from);
    match os {
        "windows" => get("LOCALAPPDATA").map(|v| v.join("Zatvor")),
        "macos" => get("HOME").map(|h| h.join("Library").join("Application Support").join("Zatvor")),
        _ => get("XDG_DATA_HOME")
            .map(|v| v.join("zatvor"))
            .or_else(|| get("HOME").map(|h| h.join(".local").join("share").join("zatvor"))),
    }
}

/// Run/ under a base directory.
pub fn run_dir(base: &Path) -> PathBuf {
    base.join("run")
}

/// Whether a process with this pid exists.
#[cfg(unix)]
pub fn pid_alive(pid: u32) -> bool {
    // 0 and negative pids would address process groups.
    let Ok(p) = i32::try_from(pid) else { return false };
    if p <= 0 {
        return false;
    }
    // SAFETY: signal 0 only checks that the process exists.
    unsafe { libc::kill(p, 0) == 0 || io::Error::last_os_error().raw_os_error() == Some(libc::EPERM) }
}

/// Whether a process with this pid exists.
#[cfg(windows)]
pub fn pid_alive(pid: u32) -> bool {
    use windows_sys::Win32::Foundation::{CloseHandle, GetLastError, ERROR_ACCESS_DENIED, STILL_ACTIVE};
    use windows_sys::Win32::System::Threading::{GetExitCodeProcess, OpenProcess, PROCESS_QUERY_LIMITED_INFORMATION};
    if pid == 0 {
        return false;
    }
    // SAFETY: plain Win32 calls; the handle is closed before returning.
    unsafe {
        let h = OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, 0, pid);
        if h.is_null() {
            return GetLastError() == ERROR_ACCESS_DENIED;
        }
        let mut code = 0u32;
        let ok = GetExitCodeProcess(h, &mut code) != 0;
        CloseHandle(h);
        ok && code == STILL_ACTIVE as u32
    }
}

/// Starts zatvord; it must return without waiting for the daemon.
pub type Spawn = Box<dyn Fn() -> io::Result<()> + Send + Sync>;

/// What the event stream reports to the app.
pub trait Sink: Send + Sync {
    /// daemon:state, daemon:subscription, daemon:warning, daemon:traffic,
    /// daemon:notify, daemon:down, daemon:up.
    fn emit(&self, event: &str, data: Value);
    /// The daemon's "show" event: someone asked for the window.
    fn show(&self);
    /// The daemon is gone because Zatvor is being uninstalled or upgraded
    /// (see take_uninstall_marker): the app must exit so its files can go.
    fn exit(&self);
}

/// A file in the run directory that `zatvor uninstall-cleanup` writes
/// before it asks the daemon to quit. The UI that sees the daemon go and
/// finds it removes it and exits: the installer closes the UI through the
/// product, never by looking for processes. Go: cmd/zatvor/uninstall.go.
const UNINSTALL_MARKER: &str = "uninstalling";
/// A marker older than this is left over from an uninstall that failed.
const MARKER_FRESH: Duration = Duration::from_secs(600);

/// Whether a fresh marker is there (an uninstall or upgrade is under way).
fn uninstalling(run: &Path) -> bool {
    std::fs::metadata(run.join(UNINSTALL_MARKER))
        .and_then(|m| m.modified())
        .map(|t| t.elapsed().map_or(true, |age| age < MARKER_FRESH))
        .unwrap_or(false)
}

/// Removes the marker and returns true when a fresh one is there.
pub fn take_uninstall_marker(run: &Path) -> bool {
    let p = run.join(UNINSTALL_MARKER);
    let fresh = uninstalling(run);
    if p.exists() {
        let _ = std::fs::remove_file(&p);
    }
    fresh
}

/// How long ensure waits for a started daemon's discovery file.
const START_WAIT: Duration = Duration::from_secs(20);

pub struct Daemon {
    run: PathBuf,
    client: Client,
    spawn: Spawn,
    start_wait: Duration,
    /// The verified daemon and the discovery it was verified from.
    conn: Mutex<Option<(Discovery, Conn)>>,
    /// (port, pid) pairs that got the token in a status request and did not
    /// prove to be our daemon; they never get it again.
    rejected: Mutex<HashSet<(u16, u32)>>,
    starting: Mutex<()>,
    /// Set by wake(): the event-stream loop is waiting out a back-off.
    woken: Mutex<bool>,
    wake_signal: Condvar,
}

impl Daemon {
    pub fn new(run: PathBuf, spawn: Spawn) -> Daemon {
        Daemon {
            run,
            client: Client::new(),
            spawn,
            start_wait: START_WAIT,
            conn: Mutex::new(None),
            rejected: Mutex::new(HashSet::new()),
            starting: Mutex::new(()),
            woken: Mutex::new(false),
            wake_signal: Condvar::new(),
        }
    }

    /// Ends the event loop's back-off wait (or the next one) at once: the
    /// daemon was just started, so waiting up to 10 s to look for it is wrong.
    pub fn wake(&self) {
        *self.woken.lock().unwrap() = true;
        self.wake_signal.notify_all();
    }

    /// Waits up to d, or until wake() was called (once per call).
    pub fn nap(&self, d: Duration) {
        let g = self.woken.lock().unwrap();
        let (mut g, _) = self.wake_signal.wait_timeout_while(g, d, |woken| !*woken).unwrap();
        *g = false;
    }

    /// The daemon of the discovery file, if it checks out (see the module
    /// comment). It never starts one.
    /// Whether --autostart should go on. A running daemon answers through
    /// GET /v1/settings; without one, startAtLogin is read (never written)
    /// from the settings file, so that nothing is started to learn it.
    pub fn start_at_login(&self) -> bool {
        if self.current().is_some() {
            if let Ok(s) = self.call("GET", "settings", None) {
                return s["startAtLogin"] != Value::Bool(false);
            }
        }
        self.run.parent().is_none_or(|base| start_at_login_file(&base.join(SETTINGS_FILE)))
    }

    pub fn verify(&self) -> Option<Conn> {
        let d = api::read_discovery(&self.run)?;
        if !pid_alive(d.pid) {
            return None;
        }
        let token = api::read_token(&self.run)?;
        // The daemon writes the token, then api.json: if api.json changed
        // meanwhile, the token may belong to another daemon.
        if api::read_discovery(&self.run)? != d || self.rejected.lock().unwrap().contains(&(d.port, d.pid)) {
            return None;
        }
        let conn = Conn::new(d.port, token);
        match self.client.probe(&conn) {
            Probe::Ok => {
                *self.conn.lock().unwrap() = Some((d, conn.clone()));
                Some(conn)
            }
            Probe::Refused => None,
            Probe::Rejected => {
                self.rejected.lock().unwrap().insert((d.port, d.pid));
                None
            }
        }
    }

    /// The verified daemon while the discovery file still names it and its
    /// pid is alive; else verify.
    fn current(&self) -> Option<Conn> {
        let d = api::read_discovery(&self.run)?;
        if let Some((cd, c)) = self.conn.lock().unwrap().as_ref() {
            if *cd == d && pid_alive(d.pid) {
                return Some(c.clone());
            }
        }
        self.verify()
    }

    /// Drops conn after it failed, so the next use verifies again.
    fn forget(&self, conn: &Conn) {
        let mut g = self.conn.lock().unwrap();
        if g.as_ref().is_some_and(|(_, c)| c == conn) {
            *g = None;
        }
    }

    /// The error body of a failed request; a daemon that did not answer or
    /// refused the token is verified again before the next one.
    fn failed(&self, conn: &Conn, f: Fail) -> Value {
        if matches!(f, Fail::Unreachable | Fail::Status(403, _)) {
            self.forget(conn);
        }
        f.into_value()
    }

    /// A verified daemon, started (once, across concurrent callers) if there
    /// is none. spawned is true when this call started it. None is started
    /// while an uninstall marker is fresh: the uninstaller writes it before
    /// it stops the daemon, so a UI that comes here after that (one still
    /// starting up, or the page's Start button) would otherwise leave a new
    /// daemon running from the files being removed. The marker stays for
    /// watch, which exits the app.
    pub fn ensure(&self) -> Result<(Conn, bool), Value> {
        let _one = self.starting.lock().unwrap_or_else(|e| e.into_inner());
        if let Some(c) = self.current() {
            return Ok((c, false));
        }
        if uninstalling(&self.run) {
            return Err(not_running());
        }
        (self.spawn)().map_err(|_| not_running())?;
        let end = Instant::now() + self.start_wait;
        loop {
            std::thread::sleep(Duration::from_millis(100));
            if let Some(c) = self.current() {
                return Ok((c, true));
            }
            if Instant::now() >= end {
                return Err(not_running());
            }
        }
    }

    /// One API request to the verified daemon (never starting one).
    pub fn call(&self, method: &str, path: &str, body: Option<&Value>) -> Result<Value, Value> {
        api::check_path(path)?;
        let conn = self.current().ok_or_else(not_running)?;
        self.client.call(&conn, method, path, body).map_err(|f| self.failed(&conn, f))
    }

    /// Streams GET /v1/<path> into dest.
    pub fn download(&self, path: &str, dest: &Path) -> Result<(), Value> {
        api::check_path(path)?;
        let conn = self.current().ok_or_else(not_running)?;
        self.client.download(&conn, path, dest).map_err(|f| self.failed(&conn, f))
    }

    /// Follows GET /v1/events forever: forwards each event to sink, emits
    /// daemon:up when a stream opens and daemon:down when it is lost, and
    /// reconnects after Backoff delays (reset by a stream that delivered an
    /// event). sleep is thread::sleep outside tests.
    pub fn watch(&self, sink: &dyn Sink, sleep: &dyn Fn(Duration)) {
        let mut backoff = Backoff::new();
        let mut up: Option<bool> = None;
        loop {
            if take_uninstall_marker(&self.run) {
                sink.exit();
                return;
            }
            if let Some(conn) = self.current() {
                match self.client.events(&conn) {
                    Ok(r) => {
                        if up != Some(true) {
                            sink.emit("daemon:up", json!({}));
                            up = Some(true);
                        }
                        let mut delivered = false;
                        let _ = api::read_sse(BufReader::new(r), |name, data| {
                            delivered = true;
                            dispatch(sink, name, data);
                        });
                        if delivered {
                            backoff.reset();
                        }
                    }
                    Err(f) => {
                        self.failed(&conn, f);
                    }
                }
            }
            if up != Some(false) {
                sink.emit("daemon:down", json!({}));
                up = Some(false);
            }
            if take_uninstall_marker(&self.run) {
                sink.exit();
                return;
            }
            sleep(backoff.next_delay());
        }
    }
}

/// The daemon's settings file in the data directory (Go appdir.SettingsFile);
/// safe and live mode share it.
const SETTINGS_FILE: &str = "settings.json";

/// startAtLogin as Go's settings.Load sees it: a missing, damaged or newer
/// file gives the default (true), and a version 1 file migrates to true.
fn start_at_login_file(path: &Path) -> bool {
    let mut raw = Vec::new();
    let read = std::fs::File::open(path).and_then(|f| f.take(1 << 20).read_to_end(&mut raw));
    let Ok(v) = read.map_err(|_| ()).and_then(|_| serde_json::from_slice::<Value>(&raw).map_err(|_| ())) else {
        return true;
    };
    match v["version"].as_u64() {
        Some(2) => v["startAtLogin"].as_bool().unwrap_or(false),
        _ => true,
    }
}

fn not_running() -> Value {
    api::error(api::DAEMON_NOT_RUNNING, "the daemon is not running")
}

/// Forwards one SSE event: state, subscription, warning, traffic, notify, protection and helper go to the
/// page as daemon:<name>; show asks for the window; others are ignored.
fn dispatch(sink: &dyn Sink, name: &str, data: &str) {
    match name {
        "show" => sink.show(),
        "state" | "subscription" | "warning" | "traffic" | "notify" | "protection" | "helper" => {
            sink.emit(&format!("daemon:{name}"), serde_json::from_str(data).unwrap_or(Value::Null))
        }
        _ => {}
    }
}

/// Starts zatvord from the directory of this executable, detached and with
/// no console window, in its default supervisor mode; --safe and
/// --data-dir are passed on when the UI got them. The child is reaped by a
/// thread, so it never lingers as a zombie.
pub fn spawner(safe: bool, data_dir: Option<PathBuf>) -> Spawn {
    Box::new(move || {
        let exe = std::env::current_exe()?;
        let dir = exe.parent().ok_or(io::ErrorKind::NotFound)?;
        let mut cmd = Command::new(dir.join(format!("zatvord{}", std::env::consts::EXE_SUFFIX)));
        if safe {
            cmd.arg("--safe");
        }
        if let Some(d) = &data_dir {
            cmd.arg("--data-dir").arg(d);
        }
        cmd.stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::null());
        detach(&mut cmd);
        let mut child = cmd.spawn()?;
        std::thread::spawn(move || child.wait());
        Ok(())
    })
}

#[cfg(windows)]
fn detach(cmd: &mut Command) {
    use std::os::windows::process::CommandExt;
    use windows_sys::Win32::System::Threading::{CREATE_NEW_PROCESS_GROUP, CREATE_NO_WINDOW};
    cmd.creation_flags(CREATE_NO_WINDOW | CREATE_NEW_PROCESS_GROUP);
}

#[cfg(unix)]
fn detach(cmd: &mut Command) {
    use std::os::unix::process::CommandExt;
    // Its own process group: a Ctrl-C in the UI's terminal does not reach it.
    cmd.process_group(0);
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::api::fake::{self, tempdir, Req, TOKEN};
    use std::io::Write;
    use std::net::TcpStream;
    use std::sync::atomic::{AtomicUsize, Ordering};
    use std::sync::{Arc, Barrier};

    fn write_discovery(run: &Path, port: u16, pid: u32) {
        std::fs::write(run.join("token"), TOKEN).unwrap();
        std::fs::write(run.join("api.json"), format!(r#"{{"version":1,"port":{port},"pid":{pid}}}"#)).unwrap();
    }

    fn ok_api() -> fake::Fake {
        fake::start(Arc::new(|_, _: &Req, s: &mut TcpStream| fake::json(s, 200, r#"{"phase":"disconnected"}"#)))
    }

    fn no_spawn() -> Spawn {
        Box::new(|| Ok(()))
    }

    /// The pid of a process that has exited and was reaped.
    fn dead_pid() -> u32 {
        let mut c = std::process::Command::new(std::env::current_exe().unwrap())
            .arg("--list")
            .stdout(std::process::Stdio::null())
            .spawn()
            .unwrap();
        c.wait().unwrap();
        c.id()
    }

    #[test]
    fn discovery_rejects_stale() {
        // pid gone: nothing is sent at all
        let run = tempdir("stale-pid");
        let f = ok_api();
        write_discovery(&run, f.port, dead_pid());
        let d = Daemon::new(run.clone(), no_spawn());
        assert_eq!(d.verify(), None);
        assert!(f.reqs.lock().unwrap().is_empty(), "a dead pid's port got a request");

        // the port answers 403: the token went only in that one status request
        let run = tempdir("stale-403");
        let f = fake::start(Arc::new(|_, _: &Req, s: &mut TcpStream| {
            fake::json(s, 403, r#"{"code":"forbidden","message":"forbidden"}"#)
        }));
        write_discovery(&run, f.port, std::process::id());
        let spawns = Arc::new(AtomicUsize::new(0));
        let sp = spawns.clone();
        let mut d = Daemon::new(
            run.clone(),
            Box::new(move || {
                sp.fetch_add(1, Ordering::SeqCst);
                Ok(())
            }),
        );
        d.start_wait = Duration::from_millis(400);
        assert_eq!(d.verify(), None);
        assert_eq!(d.ensure().unwrap_err()["code"], api::DAEMON_NOT_RUNNING);
        assert_eq!(d.call("GET", "profiles", None).unwrap_err()["code"], api::DAEMON_NOT_RUNNING);
        assert_eq!(spawns.load(Ordering::SeqCst), 1, "no daemon, so ensure started one");
        let reqs = f.reqs.lock().unwrap().clone();
        assert_eq!(reqs.len(), 1, "{reqs:?}");
        assert_eq!((reqs[0].method.as_str(), reqs[0].path.as_str()), ("GET", "/v1/status"));

        // a port that takes the request and hangs up: also only once
        let run2 = tempdir("stale-hangup");
        let h = fake::start(Arc::new(|_, _: &Req, _: &mut TcpStream| {}));
        write_discovery(&run2, h.port, std::process::id());
        let d2 = Daemon::new(run2, no_spawn());
        assert_eq!((d2.verify(), d2.verify()), (None, None));
        assert_eq!(h.reqs.lock().unwrap().len(), 1);

        // a fresh daemon in its place is used
        let ok = ok_api();
        write_discovery(&run, ok.port, std::process::id());
        assert_eq!(d.verify().map(|c| c.port), Some(ok.port));
        assert_eq!(f.reqs.lock().unwrap().len(), 1);
    }

    #[test]
    fn missing_token_sends_nothing() {
        // A missing token or a damaged file: nothing is sent.
        let run = tempdir("no-token");
        let f = ok_api();
        std::fs::write(
            run.join("api.json"),
            format!(r#"{{"version":1,"port":{},"pid":{}}}"#, f.port, std::process::id()),
        )
        .unwrap();
        let d = Daemon::new(run.clone(), no_spawn());
        assert_eq!(d.verify(), None);
        assert!(f.reqs.lock().unwrap().is_empty());
    }

    #[test]
    fn start_once() {
        let run = tempdir("start-once");
        let spawns = Arc::new(AtomicUsize::new(0));
        let (sp, r2) = (spawns.clone(), run.clone());
        let d = Arc::new(Daemon::new(
            run.clone(),
            Box::new(move || {
                sp.fetch_add(1, Ordering::SeqCst);
                let r3 = r2.clone();
                std::thread::spawn(move || {
                    std::thread::sleep(Duration::from_millis(300));
                    let f = ok_api();
                    write_discovery(&r3, f.port, std::process::id());
                    std::mem::forget(f.reqs);
                });
                Ok(())
            }),
        ));
        let b = Arc::new(Barrier::new(2));
        let ts: Vec<_> = (0..2)
            .map(|_| {
                let (d, b) = (d.clone(), b.clone());
                std::thread::spawn(move || {
                    b.wait();
                    d.ensure()
                })
            })
            .collect();
        let res: Vec<(Conn, bool)> = ts.into_iter().map(|t| t.join().unwrap().unwrap()).collect();
        assert_eq!(spawns.load(Ordering::SeqCst), 1);
        assert_eq!(res[0].0, res[1].0);
        assert_eq!(res.iter().filter(|r| r.1).count(), 1, "one of the two started it");
        assert!(!d.ensure().unwrap().1, "already running");
        assert_eq!(spawns.load(Ordering::SeqCst), 1);
    }

    #[test]
    fn call_follows_a_restarted_daemon_and_reports_unreachable() {
        let run = tempdir("call");
        let a = ok_api();
        write_discovery(&run, a.port, std::process::id());
        let d = Daemon::new(run.clone(), no_spawn());
        assert_eq!(d.call("GET", "status", None).unwrap()["phase"], "disconnected");
        // the daemon restarted on another port: the next call goes there
        let b = fake::start(Arc::new(|_, _: &Req, s: &mut TcpStream| fake::json(s, 200, r#"{"phase":"connected"}"#)));
        write_discovery(&run, b.port, std::process::id());
        assert_eq!(d.call("GET", "status", None).unwrap()["phase"], "connected");
        // a daemon that is gone without removing its file: unreachable
        let gone = std::net::TcpListener::bind("127.0.0.1:0").unwrap().local_addr().unwrap().port();
        let c = Daemon::new(run.clone(), no_spawn());
        let now = Discovery { version: 1, port: b.port, pid: std::process::id() };
        *c.conn.lock().unwrap() = Some((now, Conn::new(gone, TOKEN.into())));
        assert_eq!(c.call("POST", "disconnect", None).unwrap_err()["code"], api::DAEMON_UNREACHABLE);
        assert_eq!(c.call("GET", "status", None).unwrap()["phase"], "connected", "re-verified after the failure");
        assert_eq!(c.call("GET", "../x", None).unwrap_err()["code"], api::BAD_REQUEST);
    }

    #[derive(Default)]
    struct Rec {
        events: Mutex<Vec<String>>,
        shows: AtomicUsize,
    }

    impl Sink for Rec {
        fn emit(&self, event: &str, data: Value) {
            let d = if data == json!({}) { String::new() } else { format!(" {data}") };
            self.events.lock().unwrap().push(format!("{event}{d}"));
        }
        fn show(&self) {
            self.shows.fetch_add(1, Ordering::SeqCst);
        }
        fn exit(&self) {
            self.events.lock().unwrap().push("exit".into());
        }
    }

    #[test]
    fn protection_and_notify_events_reach_the_page() {
        let rec = Rec::default();
        dispatch(&rec, "protection", r#"{"enabled":true,"groups":[]}"#);
        dispatch(&rec, "notify", r#"{"kind":"paused","quiet":false,"text":{"ru":"a","en":"b"}}"#);
        dispatch(&rec, "helper", r#"{"state":"absent","reason":"safe_mode","since":"2026-12-01T00:00:00Z"}"#);
        dispatch(&rec, "unknown", "{}");
        let ev = rec.events.lock().unwrap().clone();
        assert_eq!(ev.len(), 3, "{ev:?}");
        assert!(ev[0].starts_with("daemon:protection {"), "{ev:?}");
        assert!(ev[1].starts_with("daemon:notify {"), "{ev:?}");
        assert!(ev[2].starts_with("daemon:helper {") && ev[2].contains("safe_mode"), "{ev:?}");
    }

    #[test]
    fn a_wake_ends_the_watch_nap_early_and_only_once() {
        let d = Arc::new(Daemon::new(tempdir("wake"), no_spawn()));
        let t = Instant::now();
        d.nap(Duration::from_millis(60));
        assert!(t.elapsed() >= Duration::from_millis(50), "no wake: the whole nap");
        let d2 = d.clone();
        let h = std::thread::spawn(move || {
            std::thread::sleep(Duration::from_millis(50));
            d2.wake();
        });
        let t = Instant::now();
        d.nap(Duration::from_secs(30));
        assert!(t.elapsed() < Duration::from_secs(10), "the wake cut the 30 s nap short");
        h.join().unwrap();
        let t = Instant::now();
        d.nap(Duration::from_millis(60));
        assert!(t.elapsed() >= Duration::from_millis(50), "a wake is used up by the nap it ended");
        d.wake(); // before the nap: the next one returns at once
        let t = Instant::now();
        d.nap(Duration::from_secs(30));
        assert!(t.elapsed() < Duration::from_secs(10));
    }

    #[test]
    fn exits_when_the_daemon_goes_for_an_uninstall() {
        let run = tempdir("uninstall-marker");
        let f = fake::start(Arc::new(|_, r: &Req, s: &mut TcpStream| {
            if r.path == "/v1/events" {
                let _ = s.write_all(b"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n");
                let _ = s.write_all(b"event: state\ndata: {\"phase\":\"disconnected\"}\n\n");
                return; // the daemon drops the stream: it quit
            }
            fake::json(s, 200, r#"{"phase":"disconnected"}"#)
        }));
        write_discovery(&run, f.port, std::process::id());
        let d = Arc::new(Daemon::new(run.clone(), no_spawn()));
        let rec = Arc::new(Rec::default());
        let (d2, rec2) = (d.clone(), rec.clone());
        let h = std::thread::spawn(move || d2.watch(&*rec2, &|_| std::thread::sleep(Duration::from_millis(1))));
        wait_for(|| rec.events.lock().unwrap().iter().any(|e| e == "daemon:down"));
        std::fs::write(run.join(UNINSTALL_MARKER), b"").unwrap();
        h.join().unwrap(); // watch returns instead of reconnecting forever
        assert_eq!(rec.events.lock().unwrap().last().unwrap(), "exit");
        assert!(!run.join(UNINSTALL_MARKER).exists(), "the marker is the acknowledgement: it is removed");
    }

    #[test]
    fn no_start_while_uninstalling() {
        // The uninstaller wrote the marker and stopped the daemon before the
        // UI (slow to start on a cold machine) got to ensure: starting one
        // now would leave it running from the files being removed.
        let run = tempdir("no-start-uninstalling");
        std::fs::write(run.join(UNINSTALL_MARKER), b"").unwrap();
        let spawns = Arc::new(AtomicUsize::new(0));
        let sp = spawns.clone();
        let mut d = Daemon::new(
            run.clone(),
            Box::new(move || {
                sp.fetch_add(1, Ordering::SeqCst);
                Ok(())
            }),
        );
        d.start_wait = Duration::from_millis(200);
        assert_eq!(d.ensure().unwrap_err()["code"], api::DAEMON_NOT_RUNNING);
        assert_eq!(spawns.load(Ordering::SeqCst), 0, "a daemon was started during an uninstall");
        assert!(run.join(UNINSTALL_MARKER).exists(), "the marker is left for watch, which exits the app");
        // a stale marker (a failed uninstall long ago) does not block a start
        let old = std::time::SystemTime::now() - Duration::from_secs(3600);
        std::fs::File::options().write(true).open(run.join(UNINSTALL_MARKER)).unwrap().set_modified(old).unwrap();
        assert!(d.ensure().is_err());
        assert_eq!(spawns.load(Ordering::SeqCst), 1);
        // a daemon that is still running is used as before
        std::fs::write(run.join(UNINSTALL_MARKER), b"").unwrap();
        let f = ok_api();
        write_discovery(&run, f.port, std::process::id());
        assert!(!d.ensure().unwrap().1);
        assert_eq!(spawns.load(Ordering::SeqCst), 1);
    }

    #[test]
    fn stale_marker_is_ignored_and_removed() {
        let run = tempdir("stale-marker");
        let p = run.join(UNINSTALL_MARKER);
        std::fs::write(&p, b"").unwrap();
        let old = std::time::SystemTime::now() - Duration::from_secs(3600);
        std::fs::File::options().write(true).open(&p).unwrap().set_modified(old).unwrap();
        assert!(!take_uninstall_marker(&run));
        assert!(!p.exists());
        std::fs::write(&p, b"").unwrap();
        assert!(take_uninstall_marker(&run));
    }

    fn wait_for(cond: impl Fn() -> bool) {
        let end = Instant::now() + Duration::from_secs(10);
        while !cond() {
            assert!(Instant::now() < end, "timed out");
            std::thread::sleep(Duration::from_millis(5));
        }
    }

    #[test]
    fn sse_reconnects() {
        let run = tempdir("sse");
        // Stream 1: two events, then the daemon drops it. Streams 2-4: the
        // connection closes without an answer. Stream 5: an event, then open.
        let f = fake::start(Arc::new(|_, r: &Req, s: &mut TcpStream| {
            if r.path != "/v1/events" {
                return fake::json(s, 200, r#"{"phase":"connected"}"#);
            }
            let n = EVENTS.fetch_add(1, Ordering::SeqCst);
            let head = "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n";
            match n {
                0 => {
                    let _ = s.write_all(head.as_bytes());
                    let _ = s.write_all(b"event: state\ndata: {\"phase\":\"connected\",\"country\":\"NL\"}\n\n");
                    let _ = s.write_all(b"event: show\ndata: {}\n\nevent: traffic\ndata: {\"up\":1}\n\n");
                }
                1..=3 => {}
                _ => {
                    let _ = s.write_all(head.as_bytes());
                    let _ = s.write_all(b"event: state\ndata: {\"phase\":\"disconnected\"}\n\n");
                    let _ = s.flush();
                    std::thread::sleep(Duration::from_secs(600));
                }
            }
        }));
        static EVENTS: AtomicUsize = AtomicUsize::new(0);
        write_discovery(&run, f.port, std::process::id());
        let d = Arc::new(Daemon::new(run, no_spawn()));
        let rec = Arc::new(Rec::default());
        let slept: Arc<Mutex<Vec<u64>>> = Arc::default();
        let (d2, rec2, sl2) = (d.clone(), rec.clone(), slept.clone());
        std::thread::spawn(move || {
            d2.watch(&*rec2, &|t| {
                sl2.lock().unwrap().push(t.as_millis() as u64);
                std::thread::sleep(Duration::from_millis(1));
            })
        });
        wait_for(|| rec.events.lock().unwrap().len() >= 6);
        assert_eq!(
            *rec.events.lock().unwrap(),
            [
                "daemon:up",
                r#"daemon:state {"country":"NL","phase":"connected"}"#,
                r#"daemon:traffic {"up":1}"#,
                "daemon:down",
                "daemon:up",
                r#"daemon:state {"phase":"disconnected"}"#,
            ]
        );
        assert_eq!(*slept.lock().unwrap(), [500, 1000, 2000, 4000]);
        assert_eq!(rec.shows.load(Ordering::SeqCst), 1);
        let streams = f.reqs.lock().unwrap().iter().filter(|r| r.path == "/v1/events").count();
        assert_eq!(streams, 5);
    }

    #[test]
    fn watch_reports_down_when_there_is_no_daemon() {
        let d = Arc::new(Daemon::new(tempdir("sse-none"), no_spawn()));
        let rec = Arc::new(Rec::default());
        let slept: Arc<Mutex<Vec<u64>>> = Arc::default();
        let (d2, rec2, sl2) = (d.clone(), rec.clone(), slept.clone());
        std::thread::spawn(move || {
            d2.watch(&*rec2, &|t| {
                let mut g = sl2.lock().unwrap();
                g.push(t.as_millis() as u64);
                if g.len() >= 7 {
                    drop(g);
                    std::thread::sleep(Duration::from_secs(600));
                }
            })
        });
        wait_for(|| slept.lock().unwrap().len() >= 7);
        assert_eq!(*rec.events.lock().unwrap(), ["daemon:down"], "down once, not per attempt");
        assert_eq!(*slept.lock().unwrap(), [500, 1000, 2000, 4000, 8000, 10000, 10000]);
    }

    #[test]
    fn start_at_login_from_the_file_without_a_daemon() {
        let base = tempdir("sal-file");
        std::fs::create_dir_all(base.join("run")).unwrap();
        let spawns = Arc::new(AtomicUsize::new(0));
        let sp = spawns.clone();
        let d = Daemon::new(
            run_dir(&base),
            Box::new(move || {
                sp.fetch_add(1, Ordering::SeqCst);
                Ok(())
            }),
        );
        let file = base.join("settings.json");
        assert!(d.start_at_login(), "no file: the Go default (true)");
        for (body, want) in [
            (r#"{"version":2,"startAtLogin":false,"ui":{"lang":"","theme":"system"}}"#, false),
            (r#"{"version":2,"startAtLogin":true}"#, true),
            (r#"{"version":1,"logLevel":"warning"}"#, true), // v1 migrates to true
            (r#"{"version":9,"startAtLogin":false}"#, true), // newer: the daemon refuses it
            ("{damaged", true),
            ("", true),
        ] {
            std::fs::write(&file, body).unwrap();
            assert_eq!(d.start_at_login(), want, "{body}");
            assert_eq!(std::fs::read_to_string(&file).unwrap(), body, "the file is never written");
        }
        assert_eq!(spawns.load(Ordering::SeqCst), 0, "reading the setting starts nothing");
        assert!(!base.join("settings.json.bak").exists());
    }

    #[test]
    fn start_at_login_from_a_running_daemon() {
        let base = tempdir("sal-api");
        let run = run_dir(&base);
        std::fs::create_dir_all(&run).unwrap();
        // The file says true, the running daemon (whose view wins) says false.
        std::fs::write(base.join("settings.json"), r#"{"version":2,"startAtLogin":true}"#).unwrap();
        let f = fake::start(Arc::new(|_, r: &Req, s: &mut TcpStream| match r.path.as_str() {
            "/v1/settings" => fake::json(s, 200, r#"{"version":2,"startAtLogin":false}"#),
            _ => fake::json(s, 200, r#"{"phase":"disconnected"}"#),
        }));
        write_discovery(&run, f.port, std::process::id());
        let d = Daemon::new(run, no_spawn());
        assert!(!d.start_at_login());
        let paths: Vec<String> = f.reqs.lock().unwrap().iter().map(|r| r.path.clone()).collect();
        assert_eq!(paths, ["/v1/status", "/v1/settings"]);
    }

    #[test]
    fn default_base_like_go() {
        let env = |pairs: &'static [(&'static str, &'static str)]| {
            move |k: &str| pairs.iter().find(|(n, _)| *n == k).map(|(_, v)| OsString::from(*v))
        };
        assert_eq!(
            default_base("windows", env(&[("LOCALAPPDATA", r"C:\Users\a\AppData\Local")])),
            Some(PathBuf::from(r"C:\Users\a\AppData\Local").join("Zatvor"))
        );
        assert_eq!(default_base("windows", env(&[("HOME", "/h")])), None);
        assert_eq!(
            default_base("macos", env(&[("HOME", "/Users/a")])),
            Some(PathBuf::from("/Users/a/Library/Application Support/Zatvor"))
        );
        assert_eq!(
            default_base("linux", env(&[("XDG_DATA_HOME", "/x"), ("HOME", "/h")])),
            Some(PathBuf::from("/x/zatvor"))
        );
        assert_eq!(
            default_base("linux", env(&[("XDG_DATA_HOME", ""), ("HOME", "/h")])),
            Some(PathBuf::from("/h/.local/share/zatvor"))
        );
        assert_eq!(default_base("linux", env(&[])), None);
    }

    #[test]
    fn pid_alive_sees_this_process_and_not_a_reaped_one() {
        assert!(pid_alive(std::process::id()));
        assert!(!pid_alive(dead_pid()));
    }
}
