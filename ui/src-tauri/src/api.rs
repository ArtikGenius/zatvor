//! The core's client of zatvord's local API (ADR 0009): the discovery and
//! token files, one HTTP client that never uses a proxy and talks only to
//! 127.0.0.1:<port> with `Host: 127.0.0.1:<port>`, and the SSE parser. The
//! token stays in this process: the page gets API bodies only.

use std::fmt;
use std::fs::File;
use std::io::{self, BufRead, Read, Write};
use std::path::Path;
use std::time::Duration;

use serde::Deserialize;
use serde_json::{json, Value};

/// Error codes the core raises itself (they are in api.Codes() and the
/// page's catalog; see the core_codes_have_texts test).
pub const DAEMON_UNREACHABLE: &str = "daemon_unreachable";
pub const DAEMON_NOT_RUNNING: &str = "daemon_not_running";
pub const BAD_REQUEST: &str = "bad_request";
pub const INTERNAL: &str = "internal";
pub const FILE_UNREADABLE: &str = "file_unreadable";
pub const FILE_UNWRITABLE: &str = "file_unwritable";
pub const FILE_TOO_LARGE: &str = "file_too_large";

/// An error body like the API's: {code, message}.
pub fn error(code: &str, message: &str) -> Value {
    json!({ "code": code, "message": message })
}

/// Run/api.json.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Deserialize)]
pub struct Discovery {
    pub version: u32,
    pub port: u16,
    pub pid: u32,
}

/// Reads Run/api.json; None when it is missing, damaged or of another version.
pub fn read_discovery(run: &Path) -> Option<Discovery> {
    let raw = read_small(&run.join("api.json"), 4096)?;
    let d: Discovery = serde_json::from_slice(&raw).ok()?;
    (d.version == 1 && d.port != 0 && d.pid != 0).then_some(d)
}

/// Reads Run/token: 64 lowercase hex, surrounding white space ignored.
pub fn read_token(run: &Path) -> Option<String> {
    let raw = read_small(&run.join("token"), 256)?;
    let tok = std::str::from_utf8(&raw).ok()?.trim();
    let ok = tok.len() == 64 && tok.bytes().all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b));
    ok.then(|| tok.to_string())
}

fn read_small(p: &Path, max: u64) -> Option<Vec<u8>> {
    let mut buf = Vec::new();
    File::open(p).ok()?.take(max + 1).read_to_end(&mut buf).ok()?;
    (buf.len() as u64 <= max).then_some(buf)
}

/// A verified daemon: its port and token. Debug never shows the token.
#[derive(Clone, PartialEq, Eq)]
pub struct Conn {
    pub port: u16,
    token: String,
}

impl Conn {
    pub fn new(port: u16, token: String) -> Conn {
        Conn { port, token }
    }
}

impl fmt::Debug for Conn {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "Conn {{ port: {} }}", self.port)
    }
}

/// Why a request failed.
#[derive(Debug, PartialEq)]
pub enum Fail {
    /// No HTTP answer (refused, reset, timed out, not HTTP).
    Unreachable,
    /// The daemon answered with this status and error body.
    Status(u16, Value),
    /// The core refused or failed on its own side (bad path, a file).
    Local(Value),
}

impl Fail {
    /// The error body for the page.
    pub fn into_value(self) -> Value {
        match self {
            Fail::Unreachable => error(DAEMON_UNREACHABLE, "the daemon did not answer"),
            Fail::Status(_, v) | Fail::Local(v) => v,
        }
    }
}

/// The outcome of the authenticated status request that verifies a daemon.
#[derive(Debug, PartialEq)]
pub enum Probe {
    /// 200 with a JSON body: our daemon.
    Ok,
    /// No connection: nothing, the token included, was sent.
    Refused,
    /// Connected but not our daemon: another answer, garbage or silence.
    Rejected,
}

/// Bounds the status request that verifies a daemon.
const PROBE_TIMEOUT: Duration = Duration::from_secs(10);
/// Bounds a whole request: connect, import and latency runs take a while.
const REQUEST_TIMEOUT: Duration = Duration::from_secs(180);
/// The daemon writes a keep-alive every 25 s; a stream silent for longer
/// than two of them is broken.
const STREAM_READ_TIMEOUT: Duration = Duration::from_secs(60);
/// Largest JSON answer read.
const MAX_ANSWER: u64 = 16 << 20;

fn agent(total: Option<Duration>, per_read: Option<Duration>) -> ureq::Agent {
    ureq::Agent::config_builder()
        .proxy(None)
        .http_status_as_error(false)
        .max_redirects(0)
        .max_redirects_will_error(false)
        .user_agent("zatvor-ui")
        .accept_encoding("")
        // A fresh loopback connection per request: none outlives a daemon restart.
        .max_idle_connections(0)
        .timeout_connect(Some(Duration::from_secs(2)))
        .timeout_global(total)
        .timeout_per_read(per_read)
        .build()
        .into()
}

/// The HTTP client. Requests are bounded; the event stream is not, but a
/// stream that stays silent past two keep-alives counts as broken.
pub struct Client {
    agent: ureq::Agent,
    probe: ureq::Agent,
    stream: ureq::Agent,
}

impl Default for Client {
    fn default() -> Self {
        Client::new()
    }
}

impl Client {
    pub fn new() -> Client {
        Client {
            agent: agent(Some(REQUEST_TIMEOUT), None),
            probe: agent(Some(PROBE_TIMEOUT), None),
            stream: agent(None, Some(STREAM_READ_TIMEOUT)),
        }
    }

    /// GET /v1/status with the token: is this our daemon?
    pub fn probe(&self, conn: &Conn) -> Probe {
        let Ok(req) = Client::builder(conn, "GET", "status").body(()) else { return Probe::Rejected };
        match self.probe.run(req) {
            Ok(resp) if resp.status() == 200 => match resp.into_body().with_config().limit(MAX_ANSWER).read_to_vec() {
                Ok(raw) if serde_json::from_slice::<Value>(&raw).is_ok_and(|v| v.is_object()) => Probe::Ok,
                _ => Probe::Rejected,
            },
            Ok(_) => Probe::Rejected,
            Err(ureq::Error::ConnectionFailed | ureq::Error::Timeout(ureq::Timeout::Connect)) => Probe::Refused,
            Err(ureq::Error::Io(e)) if e.kind() == io::ErrorKind::ConnectionRefused => Probe::Refused,
            Err(_) => Probe::Rejected,
        }
    }

    /// A request to /v1/<path> with the token. The Host header comes from
    /// the URL: exactly 127.0.0.1:<port>.
    fn builder(conn: &Conn, method: &str, path: &str) -> ureq::http::request::Builder {
        ureq::http::Request::builder()
            .method(method)
            .uri(format!("http://127.0.0.1:{}/v1/{path}", conn.port))
            .header("Authorization", format!("Bearer {}", conn.token))
    }

    /// One request. path is relative to /v1/ (see check_path); body None
    /// sends no body. A 2xx JSON body is the result; anything else a Fail.
    pub fn call(&self, conn: &Conn, method: &str, path: &str, body: Option<&Value>) -> Result<Value, Fail> {
        check_path(path).map_err(Fail::Local)?;
        let mut b = Client::builder(conn, method, path);
        if body.is_some() {
            b = b.header("Content-Type", "application/json");
        }
        let bytes = body.map(|v| v.to_string().into_bytes()).unwrap_or_default();
        let req = b.body(bytes).map_err(|_| Fail::Local(error(BAD_REQUEST, "bad request")))?;
        let resp = self.agent.run(req).map_err(|_| Fail::Unreachable)?;
        let status = resp.status().as_u16();
        let raw = resp.into_body().with_config().limit(MAX_ANSWER).read_to_vec().map_err(|_| Fail::Unreachable)?;
        answer(status, &raw)
    }

    /// Streams GET /v1/<path> into dest. On failure dest is removed.
    pub fn download(&self, conn: &Conn, path: &str, dest: &Path) -> Result<(), Fail> {
        check_path(path).map_err(Fail::Local)?;
        let req =
            Client::builder(conn, "GET", path).body(()).map_err(|_| Fail::Local(error(BAD_REQUEST, "bad request")))?;
        let resp = self.agent.run(req).map_err(|_| Fail::Unreachable)?;
        let status = resp.status().as_u16();
        let mut body = resp.into_body();
        if status != 200 {
            return Err(refused(status, body));
        }
        let unwritable = || Fail::Local(error(FILE_UNWRITABLE, "could not write the file"));
        let mut f = File::create(dest).map_err(|_| unwritable())?;
        let mut r = body.as_reader();
        let mut buf = vec![0u8; 64 << 10];
        let res = loop {
            match r.read(&mut buf) {
                Ok(0) => break f.sync_all().map_err(|_| unwritable()),
                Ok(n) => {
                    if f.write_all(&buf[..n]).is_err() {
                        break Err(unwritable());
                    }
                }
                Err(e) if e.kind() == io::ErrorKind::Interrupted => {}
                Err(_) => break Err(Fail::Unreachable),
            }
        };
        if res.is_err() {
            drop(f);
            let _ = std::fs::remove_file(dest);
        }
        res
    }

    /// Opens GET /v1/events.
    pub fn events(&self, conn: &Conn) -> Result<Box<dyn Read + Send>, Fail> {
        let req = Client::builder(conn, "GET", "events")
            .header("Accept", "text/event-stream")
            .body(())
            .map_err(|_| Fail::Local(error(BAD_REQUEST, "bad request")))?;
        let resp = self.stream.run(req).map_err(|_| Fail::Unreachable)?;
        let status = resp.status().as_u16();
        let body = resp.into_body();
        if status != 200 {
            return Err(refused(status, body));
        }
        Ok(Box::new(body.into_reader()))
    }
}

/// The Fail for a non-200 answer where a stream was expected.
fn refused(status: u16, mut body: ureq::Body) -> Fail {
    match body.with_config().limit(MAX_ANSWER).read_to_vec() {
        Ok(raw) => {
            answer(status, &raw).err().unwrap_or_else(|| Fail::Status(status, error(INTERNAL, "unexpected answer")))
        }
        Err(_) => Fail::Unreachable,
    }
}

/// A 2xx JSON body is the result (an empty one is null); any other answer is
/// a Fail with the daemon's {code, message}, or "internal" when it sent none.
fn answer(status: u16, raw: &[u8]) -> Result<Value, Fail> {
    let v = if raw.is_empty() { Some(Value::Null) } else { serde_json::from_slice::<Value>(raw).ok() };
    if (200..300).contains(&status) {
        return v.ok_or_else(|| Fail::Status(status, error(INTERNAL, "the answer is not JSON")));
    }
    let v = v.filter(|v| v["code"].is_string()).unwrap_or_else(|| error(INTERNAL, &format!("HTTP {status}")));
    Err(Fail::Status(status, v))
}

/// Checks a page-given API path: segments of [A-Za-z0-9._~-], no "." or ".."
/// segment, not the event stream (the core owns it).
pub fn check_path(path: &str) -> Result<(), Value> {
    // The one query a page may send: history?since=<UTC RFC 3339 time>.
    let path = match path.strip_prefix("history?since=") {
        Some(t) if !t.is_empty() && t.len() <= 40 && t.bytes().all(|b| b.is_ascii_digit() || b"TZ:.-".contains(&b)) => {
            "history"
        }
        _ => path,
    };
    let seg_ok = |s: &str| {
        !s.is_empty() && s != "." && s != ".." && s.bytes().all(|b| b.is_ascii_alphanumeric() || b"._~-".contains(&b))
    };
    if path.split('/').all(seg_ok) && path.split('/').next() != Some("events") {
        Ok(())
    } else {
        Err(error(BAD_REQUEST, "bad API path"))
    }
}

/// Reads a Server-Sent Events stream and calls on(event, data) for each event
/// until the stream ends.
pub fn read_sse(r: impl BufRead, mut on: impl FnMut(&str, &str)) -> io::Result<()> {
    let (mut event, mut data, mut has_data) = (String::new(), String::new(), false);
    for line in r.lines() {
        let line = line?;
        if line.is_empty() {
            if has_data {
                on(if event.is_empty() { "message" } else { &event }, &data);
            }
            event.clear();
            data.clear();
            has_data = false;
            continue;
        }
        if line.starts_with(':') {
            continue;
        }
        let (field, value) = match line.split_once(':') {
            Some((f, v)) => (f, v.strip_prefix(' ').unwrap_or(v)),
            None => (line.as_str(), ""),
        };
        match field {
            "event" => event = value.to_string(),
            "data" => {
                if has_data {
                    data.push('\n');
                }
                data.push_str(value);
                has_data = true;
            }
            _ => {}
        }
    }
    Ok(())
}

/// Reconnect delays: 0.5, 1, 2, 4, 8, then 10 s.
pub struct Backoff {
    next: Duration,
}

impl Default for Backoff {
    fn default() -> Self {
        Backoff::new()
    }
}

impl Backoff {
    pub fn new() -> Backoff {
        Backoff { next: Duration::from_millis(500) }
    }
    pub fn reset(&mut self) {
        *self = Backoff::new();
    }
    pub fn next_delay(&mut self) -> Duration {
        let d = self.next;
        self.next = (d * 2).min(Duration::from_secs(10));
        d
    }
}

#[cfg(test)]
pub mod fake {
    //! A tiny HTTP/1.1 server for tests: records every request and answers
    //! through a handler.

    use std::io::{BufRead, BufReader, Read, Write};
    use std::net::{TcpListener, TcpStream};
    use std::sync::{Arc, Mutex};

    #[derive(Clone, Debug)]
    pub struct Req {
        pub method: String,
        pub path: String,
        pub headers: Vec<(String, String)>,
        pub body: Vec<u8>,
    }

    impl Req {
        pub fn header(&self, name: &str) -> Option<&str> {
            self.headers.iter().find(|(k, _)| k.eq_ignore_ascii_case(name)).map(|(_, v)| v.as_str())
        }
    }

    pub type Handler = Arc<dyn Fn(usize, &Req, &mut TcpStream) + Send + Sync>;

    pub struct Fake {
        pub port: u16,
        pub reqs: Arc<Mutex<Vec<Req>>>,
    }

    /// Starts the server. The handler gets the request's index (from 0), the
    /// request and the stream to answer on; the connection closes when it
    /// returns.
    pub fn start(handler: Handler) -> Fake {
        let l = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = l.local_addr().unwrap().port();
        let reqs: Arc<Mutex<Vec<Req>>> = Arc::default();
        let r2 = reqs.clone();
        std::thread::spawn(move || {
            for s in l.incoming() {
                let Ok(mut s) = s else { continue };
                let Some(req) = parse(&mut s) else { continue };
                let n = {
                    let mut g = r2.lock().unwrap();
                    g.push(req.clone());
                    g.len() - 1
                };
                let h = handler.clone();
                std::thread::spawn(move || h(n, &req, &mut s));
            }
        });
        Fake { port, reqs }
    }

    fn parse(s: &mut TcpStream) -> Option<Req> {
        let mut r = BufReader::new(s.try_clone().ok()?);
        let mut line = String::new();
        r.read_line(&mut line).ok()?;
        let mut parts = line.split_whitespace();
        let method = parts.next()?.to_string();
        let path = parts.next()?.to_string();
        let mut headers = Vec::new();
        loop {
            let mut h = String::new();
            r.read_line(&mut h).ok()?;
            let h = h.trim_end();
            if h.is_empty() {
                break;
            }
            let (k, v) = h.split_once(':')?;
            headers.push((k.trim().to_string(), v.trim().to_string()));
        }
        let mut req = Req { method, path, headers, body: Vec::new() };
        let n: usize = req.header("content-length").and_then(|v| v.parse().ok()).unwrap_or(0);
        req.body.resize(n, 0);
        r.read_exact(&mut req.body).ok()?;
        Some(req)
    }

    /// Writes a whole response and closes the connection.
    pub fn respond(s: &mut TcpStream, status: u16, ctype: &str, body: &[u8]) {
        let head = format!(
            "HTTP/1.1 {status} X\r\nContent-Type: {ctype}\r\nContent-Length: {}\r\nConnection: close\r\n\r\n",
            body.len()
        );
        let _ = s.write_all(head.as_bytes());
        let _ = s.write_all(body);
        let _ = s.flush();
    }

    pub fn json(s: &mut TcpStream, status: u16, body: &str) {
        respond(s, status, "application/json", body.as_bytes());
    }

    pub const TOKEN: &str = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef";

    /// A fresh directory under the system temp dir.
    pub fn tempdir(name: &str) -> std::path::PathBuf {
        use std::sync::atomic::{AtomicUsize, Ordering};
        static N: AtomicUsize = AtomicUsize::new(0);
        let d = std::env::temp_dir().join(format!(
            "zatvor-ui-test-{}-{name}-{}",
            std::process::id(),
            N.fetch_add(1, Ordering::Relaxed)
        ));
        let _ = std::fs::remove_dir_all(&d);
        std::fs::create_dir_all(&d).unwrap();
        d
    }
}

#[cfg(test)]
mod tests {
    use super::fake::{self, tempdir, Req, TOKEN};
    use super::*;
    use std::net::TcpListener;
    use std::sync::Arc;

    fn conn(port: u16) -> Conn {
        Conn::new(port, TOKEN.to_string())
    }

    #[test]
    fn host_header_exact() {
        let f = fake::start(Arc::new(|_, _: &Req, s: &mut std::net::TcpStream| {
            fake::json(s, 200, r#"{"phase":"connected"}"#)
        }));
        let c = Client::new();
        assert_eq!(c.call(&conn(f.port), "GET", "status", None).unwrap()["phase"], "connected");
        c.call(&conn(f.port), "POST", "connect", Some(&json!({"profile": "p1"}))).unwrap();
        let reqs = f.reqs.lock().unwrap().clone();
        assert_eq!(reqs.len(), 2);
        for r in &reqs {
            assert_eq!(r.header("host"), Some(format!("127.0.0.1:{}", f.port).as_str()));
            assert_eq!(r.header("authorization"), Some(format!("Bearer {TOKEN}").as_str()));
            assert_eq!(r.header("origin"), None);
            assert_eq!(r.header("accept-encoding"), None);
        }
        assert_eq!((reqs[0].method.as_str(), reqs[0].path.as_str()), ("GET", "/v1/status"));
        assert_eq!((reqs[1].method.as_str(), reqs[1].path.as_str()), ("POST", "/v1/connect"));
        assert_eq!(reqs[1].header("content-type"), Some("application/json"));
        assert_eq!(serde_json::from_slice::<Value>(&reqs[1].body).unwrap(), json!({"profile": "p1"}));
    }

    #[test]
    fn client_no_proxy() {
        let proxy = TcpListener::bind("127.0.0.1:0").unwrap();
        proxy.set_nonblocking(true).unwrap();
        let purl = format!("http://127.0.0.1:{}", proxy.local_addr().unwrap().port());
        for k in ["HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "https_proxy", "http_proxy", "all_proxy"] {
            std::env::set_var(k, &purl);
        }
        let f = fake::start(Arc::new(|_, _: &Req, s: &mut std::net::TcpStream| fake::json(s, 200, "{}")));
        let res = Client::new().call(&conn(f.port), "GET", "status", None);
        for k in ["HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "https_proxy", "http_proxy", "all_proxy"] {
            std::env::remove_var(k);
        }
        assert_eq!(res, Ok(json!({})));
        assert_eq!(f.reqs.lock().unwrap().len(), 1, "the fake API got the request");
        match proxy.accept() {
            Err(e) if e.kind() == io::ErrorKind::WouldBlock => {}
            other => panic!("the proxy saw a connection: {other:?}"),
        }
    }

    #[test]
    fn errors_are_forwarded_and_transport_failure_is_unreachable() {
        let f = fake::start(Arc::new(|_, _: &Req, s: &mut std::net::TcpStream| {
            fake::json(s, 409, r#"{"code":"proxy_conflict","message":"m","extra":1}"#)
        }));
        let got = Client::new().call(&conn(f.port), "POST", "connect", Some(&json!({})));
        assert_eq!(got, Err(Fail::Status(409, json!({"code":"proxy_conflict","message":"m","extra":1}))));

        let dead = TcpListener::bind("127.0.0.1:0").unwrap().local_addr().unwrap().port();
        let got = Client::new().call(&conn(dead), "GET", "status", None);
        assert_eq!(got, Err(Fail::Unreachable));
        assert_eq!(Fail::Unreachable.into_value()["code"], DAEMON_UNREACHABLE);

        let f = fake::start(Arc::new(|_, _: &Req, s: &mut std::net::TcpStream| {
            fake::respond(s, 200, "text/html", b"<html>")
        }));
        let got = Client::new().call(&conn(f.port), "GET", "status", None);
        assert!(matches!(got, Err(Fail::Status(200, ref v)) if v["code"] == INTERNAL), "{got:?}");
    }

    #[test]
    fn probe_outcomes() {
        let c = Client::new();
        let ok = fake::start(Arc::new(|_, _: &Req, s: &mut std::net::TcpStream| fake::json(s, 200, "{}")));
        assert_eq!(c.probe(&conn(ok.port)), Probe::Ok);
        let refused = TcpListener::bind("127.0.0.1:0").unwrap().local_addr().unwrap().port();
        assert_eq!(c.probe(&conn(refused)), Probe::Refused);
        let forbidden = fake::start(Arc::new(|_, _: &Req, s: &mut std::net::TcpStream| fake::json(s, 403, "{}")));
        assert_eq!(c.probe(&conn(forbidden.port)), Probe::Rejected);
        let html =
            fake::start(Arc::new(|_, _: &Req, s: &mut std::net::TcpStream| fake::respond(s, 200, "text/html", b"<p>")));
        assert_eq!(c.probe(&conn(html.port)), Probe::Rejected);
        let hangup = fake::start(Arc::new(|_, _: &Req, _: &mut std::net::TcpStream| {}));
        assert_eq!(c.probe(&conn(hangup.port)), Probe::Rejected);
    }

    #[test]
    fn methods_and_empty_bodies() {
        let f = fake::start(Arc::new(|_, _: &Req, s: &mut std::net::TcpStream| fake::json(s, 200, "{}")));
        let c = Client::new();
        for m in ["POST", "PUT", "PATCH", "DELETE"] {
            c.call(&conn(f.port), m, "subscriptions/ab-1", None).unwrap();
        }
        let reqs = f.reqs.lock().unwrap().clone();
        let got: Vec<(&str, &str, usize)> =
            reqs.iter().map(|r| (r.method.as_str(), r.path.as_str(), r.body.len())).collect();
        assert_eq!(
            got,
            [
                ("POST", "/v1/subscriptions/ab-1", 0),
                ("PUT", "/v1/subscriptions/ab-1", 0),
                ("PATCH", "/v1/subscriptions/ab-1", 0),
                ("DELETE", "/v1/subscriptions/ab-1", 0)
            ]
        );
    }

    #[test]
    fn download_streams_to_the_file() {
        let f = fake::start(Arc::new(|n, _: &Req, s: &mut std::net::TcpStream| {
            if n == 0 {
                fake::respond(s, 200, "application/zip", b"PK\x03\x04zip")
            } else {
                fake::json(s, 500, r#"{"code":"internal","message":"internal error"}"#)
            }
        }));
        let dir = tempdir("download");
        let dest = dir.join("d.zip");
        Client::new().download(&conn(f.port), "diag", &dest).unwrap();
        assert_eq!(std::fs::read(&dest).unwrap(), b"PK\x03\x04zip");
        let bad = dir.join("bad.zip");
        let got = Client::new().download(&conn(f.port), "diag", &bad);
        assert!(matches!(got, Err(Fail::Status(500, ref v)) if v["code"] == "internal"), "{got:?}");
        assert!(!bad.exists(), "a failed download leaves no file");
    }

    #[test]
    fn paths_are_checked() {
        for ok in [
            "status",
            "info",
            "devtools",
            "subscriptions/ab-1_x.Y~/update",
            "diag",
            "history?since=2026-12-01T00:00:00.000Z",
        ] {
            assert_eq!(check_path(ok), Ok(()), "{ok}");
        }
        for bad in [
            "",
            "/status",
            "status/",
            "a//b",
            "../x",
            "a/./b",
            "a/..",
            "a?b",
            "a#b",
            "a%2f",
            "events",
            "a b",
            "ä",
            "history?since=",
            "history?since=x y",
            "history?since=1&z=2",
            "status?since=2026-12-01T00:00:00Z",
            "history?since=2026%2F",
        ] {
            assert_eq!(check_path(bad).unwrap_err()["code"], BAD_REQUEST, "{bad:?}");
        }
    }

    #[test]
    fn sse_parse() {
        let src = ": keep-alive\n\nevent: state\ndata: {\"phase\":\"connected\"}\n\r\nevent: show\r\ndata: {}\r\n\r\nevent: warning\ndata:{\"code\":\"a\"}\ndata: x\n\nevent: cut\ndata: 1";
        let mut got = Vec::new();
        read_sse(io::Cursor::new(src), |e, d| got.push((e.to_string(), d.to_string()))).unwrap();
        assert_eq!(
            got,
            [
                ("state".to_string(), "{\"phase\":\"connected\"}".to_string()),
                ("show".to_string(), "{}".to_string()),
                ("warning".to_string(), "{\"code\":\"a\"}\nx".to_string()),
            ]
        );
    }

    #[test]
    fn backoff_steps() {
        let mut b = Backoff::new();
        let got: Vec<u64> = (0..8).map(|_| b.next_delay().as_millis() as u64).collect();
        assert_eq!(got, [500, 1000, 2000, 4000, 8000, 10000, 10000, 10000]);
        b.reset();
        assert_eq!(b.next_delay(), Duration::from_millis(500));
    }

    #[test]
    fn discovery_and_token_files() {
        let run = tempdir("files");
        assert_eq!(read_discovery(&run), None);
        std::fs::write(run.join("api.json"), r#"{"version":1,"port":4100,"pid":77}"#).unwrap();
        assert_eq!(read_discovery(&run), Some(Discovery { version: 1, port: 4100, pid: 77 }));
        std::fs::write(run.join("api.json"), r#"{"version":2,"port":4100,"pid":77}"#).unwrap();
        assert_eq!(read_discovery(&run), None);
        std::fs::write(run.join("token"), format!("{TOKEN}\n")).unwrap();
        assert_eq!(read_token(&run).as_deref(), Some(TOKEN));
        std::fs::write(run.join("token"), TOKEN.to_uppercase()).unwrap();
        assert_eq!(read_token(&run), None);
        std::fs::write(run.join("token"), &TOKEN[1..]).unwrap();
        assert_eq!(read_token(&run), None);
    }

    #[test]
    fn conn_debug_hides_the_token() {
        assert!(!format!("{:?}", conn(1)).contains(TOKEN));
    }

    #[test]
    fn core_codes_have_texts() {
        let dir = Path::new(env!("CARGO_MANIFEST_DIR")).join("../src/i18n");
        for lang in ["ru", "en"] {
            let cat: Value = serde_json::from_slice(&std::fs::read(dir.join(format!("{lang}.json"))).unwrap()).unwrap();
            for code in [
                DAEMON_UNREACHABLE,
                DAEMON_NOT_RUNNING,
                BAD_REQUEST,
                INTERNAL,
                FILE_TOO_LARGE,
                FILE_UNREADABLE,
                FILE_UNWRITABLE,
            ] {
                for key in [format!("error.{code}"), format!("error.{code}.hint")] {
                    assert!(cat[&key].as_str().is_some_and(|s| !s.is_empty()), "{lang}.json lacks {key}");
                }
            }
        }
    }
}
