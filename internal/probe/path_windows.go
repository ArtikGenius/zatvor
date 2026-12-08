//go:build windows

package probe

import (
	"errors"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// SystemProxy follows the Windows proxy setting, resolved by WinHTTP per URL
// (auto-detect and PAC included). The setting is re-read on every call, so
// a probe calls it afresh each time. It only reads: no WinHTTP call that
// writes a setting is used anywhere.
func SystemProxy() Path { return systemProxyPath(sysWinHTTP) }

// sysWinHTTP is the real WinHTTP; tests replace it.
var sysWinHTTP winHTTP = realWinHTTP{}

var (
	winhttpDLL                        = windows.NewLazySystemDLL("winhttp.dll")
	procGetIEProxyConfigForCurrentUsr = winhttpDLL.NewProc("WinHttpGetIEProxyConfigForCurrentUser")
	procWinHttpOpen                   = winhttpDLL.NewProc("WinHttpOpen")
	procWinHttpSetTimeouts            = winhttpDLL.NewProc("WinHttpSetTimeouts")
	procWinHttpCloseHandle            = winhttpDLL.NewProc("WinHttpCloseHandle")
	procWinHttpGetProxyForURL         = winhttpDLL.NewProc("WinHttpGetProxyForUrl")
)

const (
	winhttpAccessTypeNoProxy    = 1
	winhttpAutoproxyAutoDetect  = 0x1
	winhttpAutoproxyConfigURL   = 0x2
	winhttpAutoDetectDHCP       = 0x1
	winhttpAutoDetectDNSA       = 0x2
	winhttpAccessTypeNamedProxy = 3
)

// ieProxyConfig is WINHTTP_CURRENT_USER_IE_PROXY_CONFIG.
type ieProxyConfig struct {
	AutoDetect    int32
	AutoConfigURL *uint16
	Proxy         *uint16
	ProxyBypass   *uint16
}

// autoproxyOptions is WINHTTP_AUTOPROXY_OPTIONS.
type autoproxyOptions struct {
	Flags                 uint32
	AutoDetectFlags       uint32
	AutoConfigURL         *uint16
	Reserved              uintptr
	ReservedDW            uint32
	AutoLogonIfChallenged int32
}

// proxyInfo is WINHTTP_PROXY_INFO.
type proxyInfo struct {
	AccessType  uint32
	Proxy       *uint16
	ProxyBypass *uint16
}

var procGlobalFree = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalFree")

// globalFree releases a string WinHTTP allocated for the caller.
func globalFree(p *uint16) { procGlobalFree.Call(uintptr(unsafe.Pointer(p))) }

type realWinHTTP struct{}

func (realWinHTTP) IEConfig() (ieConfig, error) {
	var c ieProxyConfig
	r, _, err := procGetIEProxyConfigForCurrentUsr.Call(uintptr(unsafe.Pointer(&c)))
	if r == 0 {
		return ieConfig{}, err
	}
	out := ieConfig{
		AutoDetect:    c.AutoDetect != 0,
		AutoConfigURL: windows.UTF16PtrToString(c.AutoConfigURL),
		Proxy:         windows.UTF16PtrToString(c.Proxy),
		Bypass:        windows.UTF16PtrToString(c.ProxyBypass),
	}
	for _, p := range []*uint16{c.AutoConfigURL, c.Proxy, c.ProxyBypass} {
		if p != nil {
			globalFree(p)
		}
	}
	return out, nil
}

func (realWinHTTP) ProxyForURL(rawURL string, cfg ieConfig) (string, error) {
	agent, _ := syscall.UTF16PtrFromString("Zatvor")
	h, _, err := procWinHttpOpen.Call(uintptr(unsafe.Pointer(agent)), winhttpAccessTypeNoProxy, 0, 0, 0)
	if h == 0 {
		return "", err
	}
	defer procWinHttpCloseHandle.Call(h)
	// Bound PAC download and WPAD discovery (resolve, connect, send, receive,
	// milliseconds); the caller also stops waiting at the probe window.
	procWinHttpSetTimeouts.Call(h, 4000, 4000, 4000, 4000)
	u16, err := syscall.UTF16PtrFromString(rawURL)
	if err != nil {
		return "", err
	}
	var opts autoproxyOptions
	if cfg.AutoDetect {
		opts.Flags |= winhttpAutoproxyAutoDetect
		opts.AutoDetectFlags = winhttpAutoDetectDHCP | winhttpAutoDetectDNSA
	}
	if cfg.AutoConfigURL != "" {
		opts.Flags |= winhttpAutoproxyConfigURL
		if opts.AutoConfigURL, err = syscall.UTF16PtrFromString(cfg.AutoConfigURL); err != nil {
			return "", err
		}
	}
	opts.AutoLogonIfChallenged = 1
	var info proxyInfo
	r, _, err := procWinHttpGetProxyForURL.Call(h, uintptr(unsafe.Pointer(u16)),
		uintptr(unsafe.Pointer(&opts)), uintptr(unsafe.Pointer(&info)))
	if r == 0 {
		if err == nil {
			err = errors.New("probe: WinHttpGetProxyForUrl failed")
		}
		return "", err
	}
	list := ""
	if info.AccessType == winhttpAccessTypeNamedProxy {
		list = windows.UTF16PtrToString(info.Proxy)
	}
	for _, p := range []*uint16{info.Proxy, info.ProxyBypass} {
		if p != nil {
			globalFree(p)
		}
	}
	return list, nil
}
