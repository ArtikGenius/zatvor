package api

import (
	"slices"

	"github.com/ArtikGenius/zatvor/internal/devtools"
	"github.com/ArtikGenius/zatvor/internal/engine"
	"github.com/ArtikGenius/zatvor/internal/protect"
	"github.com/ArtikGenius/zatvor/internal/subsvc"
)

// Codes are the error codes of the latency test results.
const (
	// CodeBusy: a latency test is already running (HTTP 409).
	CodeBusy = "busy"
	// CodeLatencyFailed: the profile could not be measured (Xray did not
	// start for it, or the probe failed).
	CodeLatencyFailed = "latency_failed"
	// CodeLatencyTimeout: the probe through the profile got no answer in
	// time.
	CodeLatencyTimeout = "latency_timeout"
)

// UI-only codes: the UI raises them itself when it cannot reach the daemon
// or cannot read or write a file the user picked; no route returns them.
const (
	CodeDaemonUnreachable = "daemon_unreachable"
	CodeDaemonNotRunning  = "daemon_not_running"
	CodeFileUnreadable    = "file_unreadable"
	CodeFileUnwritable    = "file_unwritable"
	// CodeFileTooLarge: a picked file does not fit in one import request.
	CodeFileTooLarge = "file_too_large"
)

// Codes is every code a client can meet: the API's own, the engine's (as
// errors and warnings, also in State.Err and State.Warnings), subsvc's (also
// in the "subscription" events), the developer-tool codes, the latency codes
// the protection codes and the UI-only ones. The UI keeps a text and a hint for each in both
// languages (TestUICatalogHasEveryCode); TestCodesComplete keeps this list
// whole. Sorted, without duplicates.
func Codes() []string {
	cs := []string{
		CodeForbidden, CodeBadRequest, CodeNotFound, CodeBodyTooLarge, CodeSettingsEmpty,
		CodeInternal, CodeShuttingDown, CodeBusy, CodeLatencyFailed, CodeLatencyTimeout,
		CodeDaemonUnreachable, CodeDaemonNotRunning, CodeFileUnreadable, CodeFileUnwritable,
		CodeFileTooLarge,

		engine.CodeCanceled, engine.CodeSuperseded, engine.CodePortsUnavailable, engine.CodeBuildFailed,
		engine.CodeGeoPrepareFailed, engine.CodeGeoMissingTag, engine.CodeConfigInvalid,
		engine.CodeXrayTestFailed, engine.CodeXrayStartFailed, engine.CodeCheckUnknown, engine.CodeCheckBad, engine.CodeCheckVolume,
		engine.CodeProxyConflict, engine.CodeProxyApplyFailed, engine.CodeProxyRevertFailed,
		engine.CodeXrayExited, engine.CodeXrayGaveUp, engine.CodeNoConflict, engine.CodeNotConnected,
		engine.WarnProxyDrift, engine.WarnProxyKeptForeign, engine.WarnPortsNotSaved,
		engine.WarnGeoFetchFailed, engine.WarnGeoSwitchFailed, engine.WarnXrayNotInJob,

		subsvc.CodeNoTunnel, subsvc.CodeDeviceLimit, subsvc.CodeHWIDRequired, subsvc.CodeEncrypted,
		subsvc.CodeClashUnsupported, subsvc.CodeNotSubscription, subsvc.CodeEmpty, subsvc.CodeNetwork,
		subsvc.CodeHTTPStatus, subsvc.CodeInvalidProfiles, subsvc.CodeNotFound, subsvc.CodeInvalidURL,
		subsvc.CodeStore, subsvc.CodeCanceled, subsvc.CodeNoProviderRouting, subsvc.CodeNoHappRouting,
		subsvc.CodeInvalidRouting, subsvc.CodeBadRequest, subsvc.CodeInvalidProfile,
		subsvc.CodeEncryptedNotSupported, subsvc.CodeClashNotSupported, subsvc.CodeUnrecognized,
		subsvc.CodeRoutingNeedsSubscription, subsvc.CodeManualSubscription,

		devtools.CodeConflict, devtools.CodeUnsupported, devtools.CodeIO, devtools.CodeChangedByOther,

		protect.CodeBadApp, protect.CodeBadRule, protect.CodeNothingToUndo,
		protect.CodeRunNotAllowed, protect.CodeBadRun,
	}
	slices.Sort(cs)
	return slices.Compact(cs)
}
