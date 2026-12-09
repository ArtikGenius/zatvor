package api

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/ArtikGenius/zatvor/internal/devtools"
	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/history"
	"github.com/ArtikGenius/zatvor/internal/profile"
	"github.com/ArtikGenius/zatvor/internal/protect"
	"github.com/ArtikGenius/zatvor/internal/settings"
	"github.com/ArtikGenius/zatvor/internal/subsvc"
	"github.com/ArtikGenius/zatvor/internal/sysapi"
)

// API error codes of the API itself; domain errors keep their own codes.
const (
	CodeForbidden     = "forbidden"
	CodeBadRequest    = "bad_request"
	CodeNotFound      = "not_found"
	CodeBodyTooLarge  = "body_too_large"
	CodeSettingsEmpty = "settings_empty"
	CodeInternal      = "internal"
	// CodeShuttingDown: the daemon began to shut down; nothing reached the
	// services (HTTP 503).
	CodeShuttingDown = "shutting_down"
)

// CodeBusy, CodeLatencyFailed and CodeLatencyTimeout are in codes.go.

// Error is an API error with a stable code and an English developer
// message. A Backend returns it for failures that have no domain error, such
// as an unknown profile ID (CodeNotFound).
type Error struct{ Code, Message string }

func (e *Error) Error() string { return "api: " + e.Code + ": " + e.Message }

// errorJSON is the body of every error response.
type errorJSON struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Status codes by error code. Codes not listed are 422: the request was
// understood but the operation failed.
var codeStatus = map[string]int{
	CodeForbidden:                       http.StatusForbidden,
	CodeBadRequest:                      http.StatusBadRequest,
	CodeNotFound:                        http.StatusNotFound,
	CodeBodyTooLarge:                    http.StatusRequestEntityTooLarge,
	CodeSettingsEmpty:                   http.StatusBadRequest,
	CodeInternal:                        http.StatusInternalServerError,
	CodeShuttingDown:                    http.StatusServiceUnavailable,
	CodeBusy:                            http.StatusConflict,
	subsvc.CodeInvalidURL:               http.StatusBadRequest,
	subsvc.CodeRoutingNeedsSubscription: http.StatusBadRequest,
	subsvc.CodeManualSubscription:       http.StatusConflict,
	// subsvc.CodeNotFound is "not_found" as well.
	engine.CodeProxyConflict:    http.StatusConflict,
	engine.CodeNoConflict:       http.StatusConflict,
	engine.CodeNotConnected:     http.StatusConflict,
	engine.CodeSuperseded:       http.StatusConflict,
	devtools.CodeConflict:       http.StatusConflict,
	devtools.CodeChangedByOther: http.StatusConflict,
	protect.CodeNothingToUndo:   http.StatusConflict,
}

// errorOf maps err to its response. Only the code and message of a typed
// error are used, never err.Error() of the chain, which can hold a URL or a
// path.
func errorOf(err error) (int, errorJSON) {
	var body errorJSON
	var (
		ae *Error
		ee *engine.Error
		se *subsvc.Error
		de *devtools.Error
		pe *protect.Error
		mb *http.MaxBytesError
	)
	switch {
	case errors.As(err, &ae):
		body = errorJSON{ae.Code, ae.Message}
	case errors.As(err, &ee):
		body = errorJSON{ee.Code, ee.Message}
	case errors.As(err, &se):
		body = errorJSON{se.Code, se.Message}
	case errors.As(err, &de):
		body = errorJSON{de.Code, "devtools: " + de.Target + ": " + de.Code}
	case errors.As(err, &pe):
		body = errorJSON{pe.Code, pe.Message}
	case errors.Is(err, protect.ErrNoGroup):
		body = errorJSON{CodeNotFound, "no such protection group"}
	case errors.Is(err, protect.ErrBadPause):
		body = errorJSON{CodeBadRequest, "a pause is 15 or 60 minutes"}
	case errors.As(err, &mb):
		body = errorJSON{CodeBodyTooLarge, fmt.Sprintf("request body over %d bytes", MaxBody)}
	case errors.Is(err, settings.ErrRefuseEmpty):
		body = errorJSON{CodeSettingsEmpty, "refusing to overwrite the settings with empty ones"}
	default:
		body = errorJSON{CodeInternal, "internal error"}
	}
	if body.Code == "" {
		body = errorJSON{CodeInternal, "internal error"}
	}
	st, ok := codeStatus[body.Code]
	if !ok {
		st = http.StatusUnprocessableEntity
	}
	return st, body
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		status = http.StatusInternalServerError
		b, _ = json.Marshal(errorJSON{CodeInternal, "internal error"})
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	w.Write(append(b, '\n'))
}

func writeError(w http.ResponseWriter, err error) {
	st, body := errorOf(err)
	writeJSON(w, st, body)
}

func badRequest(msg string) error { return &Error{CodeBadRequest, msg} }

// decode reads exactly one JSON value from the (size-capped) body.
func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	err := dec.Decode(v)
	if err == nil {
		if err = dec.Decode(&struct{}{}); err == io.EOF {
			return nil
		} else if err == nil {
			return badRequest("more than one JSON value in the body")
		}
	}
	var mb *http.MaxBytesError
	if errors.As(err, &mb) {
		return err
	}
	return badRequest("invalid JSON body")
}

// handler is the whole API: the request checks, then the routes.
func (s *Server) handler(host, token string) http.Handler {
	mux := http.NewServeMux()
	s.routes(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, &Error{CodeNotFound, "no such endpoint"})
	})
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, host, want) {
			writeJSON(w, http.StatusForbidden, errorJSON{CodeForbidden, CodeForbidden})
			return
		}
		// ServeMux would answer an unclean path with a text/html redirect.
		if path.Clean(r.URL.Path) != r.URL.Path {
			writeError(w, &Error{CodeNotFound, "no such endpoint"})
			return
		}
		if r.ContentLength > MaxBody {
			writeError(w, &http.MaxBytesError{Limit: MaxBody})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, MaxBody)
		mux.ServeHTTP(w, r)
	})
}

// allowed checks, in this order: Host is exactly our "127.0.0.1:<port>"
// (DNS rebinding), Origin is absent, empty or "null" (cross-origin pages;
// 1c adds the UI's own origin), and the bearer token matches in constant
// time.
func allowed(r *http.Request, host string, want []byte) bool {
	if r.Host != host {
		return false
	}
	switch o := r.Header.Values("Origin"); {
	case len(o) > 1:
		return false
	case len(o) == 1 && o[0] != "" && o[0] != "null":
		return false
	}
	auth := r.Header.Values("Authorization")
	return len(auth) == 1 && subtle.ConstantTimeCompare([]byte(auth[0]), want) == 1
}

// routes registers every /v1 endpoint.
func (s *Server) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/status", s.status)
	mux.HandleFunc("GET /v1/info", s.info)
	mux.HandleFunc("GET /v1/events", s.events)
	mux.HandleFunc("GET /v1/profiles", s.profiles)
	mux.HandleFunc("POST /v1/connect", s.connect)
	mux.HandleFunc("POST /v1/disconnect", s.disconnect)
	mux.HandleFunc("GET /v1/subscriptions", s.subscriptions)
	mux.HandleFunc("POST /v1/subscriptions", s.addSubscription)
	mux.HandleFunc("POST /v1/import", s.importText)
	mux.HandleFunc("POST /v1/subscriptions/{id}/update", s.updateSubscription)
	mux.HandleFunc("DELETE /v1/subscriptions/{id}", s.removeSubscription)
	mux.HandleFunc("PATCH /v1/subscriptions/{id}", s.editSubscription)
	mux.HandleFunc("GET /v1/settings", s.getSettings)
	mux.HandleFunc("PUT /v1/settings", s.putSettings)
	mux.HandleFunc("GET /v1/devtools", s.getDevtools)
	mux.HandleFunc("POST /v1/devtools", s.devtools)
	mux.HandleFunc("POST /v1/proxy/resolve-conflict", s.resolveConflict)
	mux.HandleFunc("POST /v1/show", s.show)
	mux.HandleFunc("POST /v1/latency", s.latency)
	mux.HandleFunc("POST /v1/quit", s.quit)
	mux.HandleFunc("POST /v1/check", s.check)
	mux.HandleFunc("GET /v1/diag", s.diag)
	mux.HandleFunc("GET /v1/history", s.history)
	mux.HandleFunc("GET /v1/stats", s.stats)
	mux.HandleFunc("GET /v1/helper", s.getHelper)
	mux.HandleFunc("GET /v1/protection", s.getProtection)
	mux.HandleFunc("PUT /v1/protection", s.putProtection)
	mux.HandleFunc("POST /v1/protection/pause", s.pauseProtection)
	mux.HandleFunc("POST /v1/protection/resume", s.resumeProtection)
	mux.HandleFunc("POST /v1/protection/undo", s.undoProtection)
	mux.HandleFunc("POST /v1/protection/close", s.closeProtection)
	mux.HandleFunc("POST /v1/protection/keep", s.keepProtection)
	mux.HandleFunc("POST /v1/run/check", s.runCheck)
	mux.HandleFunc("POST /v1/run", s.startRun)
	mux.HandleFunc("GET /v1/run/{id}", s.runStatus)
	mux.HandleFunc("GET /v1/apps", s.apps)
	mux.HandleFunc("GET /v1/networks", s.networks)
}

var okJSON = struct {
	OK bool `json:"ok"`
}{true}

// Info is GET /v1/info: facts the UI shows and the User-Agent preset strings
// (the UI cannot build them: version and OS are the daemon's).
type Info struct {
	Version     string    `json:"version"`
	OS          string    `json:"os"`
	XrayVersion string    `json:"xrayVersion"`
	UAPresets   UAPresets `json:"uaPresets"`
}

// UAPresets are the three User-Agent presets of a subscription.
type UAPresets struct {
	Zatvor         string `json:"zatvor"`
	HappCompatible string `json:"happCompatible"`
	Happ           string `json:"happ"`
}

func (s *Server) info(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.b.Info())
}

func (s *Server) status(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.b.Status())
}

func (s *Server) profiles(w http.ResponseWriter, _ *http.Request) {
	ps := s.b.Profiles()
	out := make([]ProfileInfo, 0, len(ps))
	for _, p := range ps {
		out = append(out, profileInfo(p))
	}
	writeJSON(w, http.StatusOK, struct {
		Profiles []ProfileInfo `json:"profiles"`
	}{out})
}

func (s *Server) connect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Profile string `json:"profile"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.Profile == "" {
		writeError(w, badRequest("profile is required"))
		return
	}
	if err := s.b.Connect(opContext(r), req.Profile); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.b.Status())
}

func (s *Server) disconnect(w http.ResponseWriter, r *http.Request) {
	if err := s.b.Disconnect(opContext(r)); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.b.Status())
}

func (s *Server) resolveConflict(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Force *bool `json:"force"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.Force == nil {
		writeError(w, badRequest("force is required"))
		return
	}
	if err := s.b.ResolveConflict(opContext(r), *req.Force); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.b.Status())
}

func (s *Server) subscriptions(w http.ResponseWriter, _ *http.Request) {
	subs := s.b.Subscriptions()
	out := make([]SubscriptionInfo, 0, len(subs))
	for _, sub := range subs {
		out = append(out, subscriptionInfo(sub))
	}
	writeJSON(w, http.StatusOK, struct {
		Subscriptions []SubscriptionInfo `json:"subscriptions"`
	}{out})
}

func (s *Server) addSubscription(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
		UA  string `json:"ua"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.URL == "" {
		writeError(w, badRequest("url is required"))
		return
	}
	sub, diff, err := s.b.AddSubscription(opContext(r), req.URL, req.UA)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Subscription SubscriptionInfo `json:"subscription"`
		Diff         diffJSON         `json:"diff"`
	}{subscriptionInfo(sub), diffOf(diff)})
}

// importText: POST /v1/import. The text holds secrets and is never echoed.
func (s *Server) importText(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Text         string `json:"text"`
		UA           string `json:"ua"`
		Subscription string `json:"subscription"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		writeError(w, badRequest("text is required"))
		return
	}
	res, err := s.b.ImportText(opContext(r), req.Text, subsvc.ImportOptions{UA: req.UA, Subscription: req.Subscription})
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Kind         string           `json:"kind"`
		Subscription SubscriptionInfo `json:"subscription"`
		Diff         diffJSON         `json:"diff"`
	}{res.Kind, subscriptionInfo(res.Subscription), diffOf(res.Diff)})
}

func (s *Server) updateSubscription(w http.ResponseWriter, r *http.Request) {
	diff, err := s.b.UpdateSubscription(opContext(r), r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Diff diffJSON `json:"diff"`
	}{diffOf(diff)})
}

func (s *Server) removeSubscription(w http.ResponseWriter, r *http.Request) {
	if err := s.b.RemoveSubscription(r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okJSON)
}

func (s *Server) getSettings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.b.Settings())
}

// editSubscription: PATCH /v1/subscriptions/{id}. Unknown fields, the URL
// included, are refused.
func (s *Server) editSubscription(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UA         *string `json:"ua"`
		SendDevice *bool   `json:"sendDevice"`
		Routing    *struct {
			Kind   string `json:"kind"`
			Preset string `json:"preset"`
		} `json:"routing"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var mb *http.MaxBytesError
		if errors.As(err, &mb) {
			writeError(w, err)
		} else {
			writeError(w, badRequest("body is not a valid subscription edit"))
		}
		return
	}
	if dec.More() {
		writeError(w, badRequest("more than one JSON value in the body"))
		return
	}
	e := subsvc.EditRequest{UA: req.UA, SendDevice: req.SendDevice}
	if rt := req.Routing; rt != nil {
		src := profile.Source{Kind: profile.SourceKind(rt.Kind), Preset: profile.Preset(rt.Preset)}
		switch src.Kind {
		case profile.SourceProvider, profile.SourceHapp:
			if rt.Preset != "" {
				writeError(w, badRequest("routing.preset is only for kind preset"))
				return
			}
		case profile.SourcePreset:
			switch src.Preset {
			case profile.PresetAllProxy, profile.PresetAllExceptRU, profile.PresetSelectedOnly:
			default:
				writeError(w, badRequest("routing.preset must be all-proxy, all-except-ru or selected-only"))
				return
			}
		default:
			writeError(w, badRequest("routing.kind must be provider, preset or happ"))
			return
		}
		e.Routing = &src
	}
	sub, err := s.b.EditSubscription(r.PathValue("id"), e)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Subscription SubscriptionInfo `json:"subscription"`
	}{subscriptionInfo(sub)})
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var req settings.Settings
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	saved, err := s.b.PutSettings(req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

// getDevtools: GET /v1/devtools. Read-only: the on/off choice and the targets'
// current state, with no file written.
func (s *Server) getDevtools(w http.ResponseWriter, _ *http.Request) {
	on, targets := s.b.DevTools()
	if targets == nil {
		targets = []devtools.Target{}
	}
	writeJSON(w, http.StatusOK, struct {
		On      bool              `json:"on"`
		Targets []devtools.Target `json:"targets"`
	}{on, targets})
}

func (s *Server) devtools(w http.ResponseWriter, r *http.Request) {
	var req struct {
		On *bool `json:"on"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.On == nil {
		writeError(w, badRequest("on is required"))
		return
	}
	targets, err := s.b.SetDevTools(*req.On)
	if err != nil {
		writeError(w, err)
		return
	}
	if targets == nil {
		targets = []devtools.Target{}
	}
	writeJSON(w, http.StatusOK, struct {
		Targets []devtools.Target `json:"targets"`
	}{targets})
}

func (s *Server) show(w http.ResponseWriter, _ *http.Request) {
	s.b.Show()
	writeJSON(w, http.StatusOK, okJSON)
}

// LatencyResult is the outcome for one profile: the time to the response
// headers in milliseconds, or a code.
type LatencyResult struct {
	ID   string `json:"id"`
	MS   *int   `json:"ms,omitempty"`
	Code string `json:"code,omitempty"`
}

// latency: POST /v1/latency {"ids"?: [...]}; no ids means every profile. The
// body may be empty.
func (s *Server) latency(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			writeError(w, err)
			return
		}
	}
	res, err := s.b.Latency(opContext(r), req.IDs)
	if err != nil {
		writeError(w, err)
		return
	}
	if res == nil {
		res = []LatencyResult{}
	}
	writeJSON(w, http.StatusOK, struct {
		Results []LatencyResult `json:"results"`
	}{res})
}

// quit answers 202 first; only then does it ask the daemon to stop, which
// disconnects, reverts its journal and exits.
func (s *Server) quit(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusAccepted, okJSON)
	_ = http.NewResponseController(w).Flush()
	s.b.Quit()
}

// check answers with the engine.CheckResult of a fresh tunnel check.
func (s *Server) check(w http.ResponseWriter, r *http.Request) {
	res, err := s.b.Check(opContext(r))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// diag answers with the diagnostics zip, the one response that is not
// JSON. The zip is built in memory first, so a failure at any point is
// still a JSON error and never a cut-off zip.
func (s *Server) diag(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	if err := s.b.Diag(r.Context(), &buf); err != nil {
		writeError(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", `attachment; filename="zatvor-diag.zip"`)
	h.Set("Content-Length", strconv.Itoa(buf.Len()))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	w.Write(buf.Bytes())
}

// history answers with the events since the RFC 3339 time in ?since= (all
// of them without it).
func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	var since time.Time
	if v := r.URL.Query().Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeError(w, badRequest("since is not an RFC 3339 time"))
			return
		}
		since = t
	}
	ev := s.b.History(since)
	if ev == nil {
		ev = []history.Event{}
	}
	writeJSON(w, http.StatusOK, struct {
		Events []history.Event `json:"events"`
	}{ev})
}

func (s *Server) stats(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.b.Stats())
}

// getHelper: GET /v1/helper, the sysapi.HelperStatus.
func (s *Server) getHelper(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.b.Helper())
}

func (s *Server) getProtection(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.b.Protection())
}

// putProtection: PUT /v1/protection with a settings.Protection. Unknown
// fields are refused; an invalid configuration is 422 bad_app or bad_rule
// (400 for malformed mode, ids, timer or MACs) and nothing is saved.
func (s *Server) putProtection(w http.ResponseWriter, r *http.Request) {
	var p settings.Protection
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		var mb *http.MaxBytesError
		if errors.As(err, &mb) {
			writeError(w, err)
		} else {
			writeError(w, badRequest("body is not a protection configuration"))
		}
		return
	}
	if dec.More() {
		writeError(w, badRequest("more than one JSON value in the body"))
		return
	}
	if err := protect.Validate(p); err != nil {
		var pe *protect.Error
		if errors.As(err, &pe) && pe.Code == CodeBadRequest {
			writeError(w, badRequest(pe.Message))
			return
		}
		writeError(w, err)
		return
	}
	v, err := s.b.PutProtection(p)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// pauseProtection: POST /v1/protection/pause {"minutes": 15 | 60}.
func (s *Server) pauseProtection(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Minutes *int `json:"minutes"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.Minutes == nil || (*req.Minutes != 15 && *req.Minutes != 60) {
		writeError(w, badRequest("minutes must be 15 or 60"))
		return
	}
	s.protectionOp(w, func() error { return s.b.PauseProtection(time.Duration(*req.Minutes) * time.Minute) })
}

func (s *Server) resumeProtection(w http.ResponseWriter, _ *http.Request) {
	s.protectionOp(w, s.b.ResumeProtection)
}

func (s *Server) undoProtection(w http.ResponseWriter, _ *http.Request) {
	s.protectionOp(w, s.b.UndoProtection)
}

// closeProtection: POST /v1/protection/close {"group"?}; no group (or an
// empty body) closes every frozen group.
func (s *Server) closeProtection(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Group string `json:"group"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			writeError(w, err)
			return
		}
	}
	s.protectionOp(w, func() error { return s.b.CloseProtection(req.Group) })
}

// keepProtection: POST /v1/protection/keep {"group"}: keep it frozen for
// this episode (no close timer); nothing is saved.
func (s *Server) keepProtection(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Group string `json:"group"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.Group == "" {
		writeError(w, badRequest("group is required"))
		return
	}
	s.protectionOp(w, func() error { return s.b.KeepProtection(req.Group) })
}

// protectionOp runs op and answers with the protection state.
func (s *Server) protectionOp(w http.ResponseWriter, op func() error) {
	if err := op(); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.b.Protection())
}

// runCheck: POST /v1/run/check {"group"?}: may a command run protected now.
func (s *Server) runCheck(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Group string `json:"group"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			writeError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, s.b.RunCheck(req.Group))
}

// procRef is a process as the CLI names it: PID and creation time.
type procRef struct {
	PID     int       `json:"pid"`
	Created time.Time `json:"created"`
}

// startRun: POST /v1/run {"group"?, "command", "pid", "created", "cli":
// {"pid", "created"}}: registers the process the CLI started (suspended on
// Windows) as an ad-hoc group.
func (s *Server) startRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Group   string    `json:"group"`
		Command string    `json:"command"`
		PID     int       `json:"pid"`
		Created time.Time `json:"created"`
		CLI     procRef   `json:"cli"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.PID <= 0 || req.Created.IsZero() || req.CLI.PID <= 0 || req.CLI.Created.IsZero() {
		writeError(w, badRequest("pid, created and cli (pid, created) are required"))
		return
	}
	h, err := s.b.StartRun(protect.RunSpec{Group: req.Group, Command: req.Command,
		Root: sysapi.ProcID{PID: req.PID, Created: req.Created}, CLI: sysapi.ProcID{PID: req.CLI.PID, Created: req.CLI.Created}})
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, h)
}

// runStatus: GET /v1/run/{id}: whether the run is over and whether the
// daemon closed it in freeze.
func (s *Server) runStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.b.RunStatus(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) apps(w http.ResponseWriter, _ *http.Request) {
	apps := s.b.Apps()
	if apps == nil {
		apps = []protect.AppInfo{}
	}
	writeJSON(w, http.StatusOK, struct {
		Apps []protect.AppInfo `json:"apps"`
	}{apps})
}

func (s *Server) networks(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.b.Networks())
}

// ProfileInfo is a profile as the API lists it: no server address, no
// credentials, no link.
type ProfileInfo struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Subscription string `json:"subscription"`
	Kind         string `json:"kind"`               // "link" or "json"
	Protocol     string `json:"protocol,omitempty"` // the link scheme
	Routing      string `json:"routing"`            // the routing source kind
	Disabled     bool   `json:"disabled"`
}

func profileInfo(p profile.Profile) ProfileInfo {
	pi := ProfileInfo{ID: p.ID, Name: p.Name, Subscription: p.SubscriptionID, Kind: "json",
		Routing: string(p.RoutingSource.Kind), Disabled: p.Disabled}
	if pi.Routing == "" {
		pi.Routing = string(profile.SourceProvider)
	}
	if p.Node != nil {
		pi.Kind, pi.Protocol = "link", p.Node.Scheme
	}
	return pi
}

// SubscriptionInfo is a subscription as the API lists it: the URL reduced to
// its host, no profiles (only their count), no provider links.
type SubscriptionInfo struct {
	ID               string      `json:"id"`
	Host             string      `json:"host"`
	Title            string      `json:"title"`
	UA               string      `json:"ua"`
	SendDevice       bool        `json:"sendDevice"`
	Upload           int64       `json:"upload"`
	Download         int64       `json:"download"`
	Total            int64       `json:"total"`
	Expire           *time.Time  `json:"expire,omitempty"`
	UpdateInterval   int64       `json:"updateIntervalSec"`
	Announce         string      `json:"announce,omitempty"`
	HWIDNotSupported bool        `json:"hwidNotSupported"`
	HWIDLimitReached bool        `json:"hwidLimitReached"`
	LastGood         *time.Time  `json:"lastGood,omitempty"`
	Profiles         int         `json:"profiles"`
	HappHint         bool        `json:"happHint"`
	Manual           bool        `json:"manual"`
	Routing          RoutingInfo `json:"routing"`
	// HasProviderRouting: the provider sent routing rules; HasHappRouting: the user imported a Happ routing profile.
	HasProviderRouting bool `json:"hasProviderRouting"`
	HasHappRouting     bool `json:"hasHappRouting"`
	// SupportURL is the provider's support-url header (a link, not a secret).
	SupportURL string `json:"supportUrl,omitempty"`
}

// RoutingInfo is a subscription's routing choice. Preset is set for kind
// "preset" only.
type RoutingInfo struct {
	Kind   string `json:"kind"`
	Preset string `json:"preset,omitempty"`
}

func subscriptionInfo(s profile.Subscription) SubscriptionInfo {
	si := SubscriptionInfo{
		ID: s.ID, Host: profile.URLHost(s.URL), Title: s.Title, UA: s.UA, SendDevice: s.SendDevice,
		Upload: s.Info.Upload, Download: s.Info.Download, Total: s.Info.Total,
		UpdateInterval: int64(s.Info.UpdateInterval / time.Second), Announce: s.Info.Announce,
		HWIDNotSupported: s.Info.HWIDNotSupported, HWIDLimitReached: s.Info.HWIDLimitReached,
		Profiles: len(s.Profiles), HappHint: s.HappHint, Manual: s.Manual, SupportURL: s.Info.SupportURL,
		HasProviderRouting: s.ProviderRouting != nil, HasHappRouting: s.HappRouting != nil,
	}
	switch {
	case s.Routing != nil:
		si.Routing = RoutingInfo{string(s.Routing.Kind), string(s.Routing.Preset)}
	case s.ProviderRouting != nil:
		si.Routing = RoutingInfo{Kind: string(profile.SourceProvider)}
	default:
		si.Routing = RoutingInfo{string(profile.SourcePreset), string(profile.PresetAllProxy)}
	}
	if !s.Info.Expire.IsZero() {
		t := s.Info.Expire
		si.Expire = &t
	}
	if !s.LastGood.IsZero() {
		t := s.LastGood
		si.LastGood = &t
	}
	return si
}

// diffJSON is profile.Diff with lower-case keys and no null lists.
type diffJSON struct {
	Added    []string `json:"added"`
	Removed  []string `json:"removed"`
	Changed  []string `json:"changed"`
	Warnings []string `json:"warnings"`
}

func diffOf(d profile.Diff) diffJSON {
	nz := func(s []string) []string {
		if s == nil {
			return []string{}
		}
		return s
	}
	return diffJSON{nz(d.Added), nz(d.Removed), nz(d.Changed), nz(d.Warnings)}
}
