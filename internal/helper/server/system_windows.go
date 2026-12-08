package server

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	secur32                       = windows.NewLazySystemDLL("secur32.dll")
	procLsaEnumerateLogonSessions = secur32.NewProc("LsaEnumerateLogonSessions")
	procLsaFreeReturnBuffer       = secur32.NewProc("LsaFreeReturnBuffer")

	advapi32            = windows.NewLazySystemDLL("advapi32.dll")
	procRegCreateKeyExW = advapi32.NewProc("RegCreateKeyExW")
)

// LogonSessions is the real Deps.Sessions: the LUIDs (LogonKey form) of the
// logon sessions that exist now (LsaEnumerateLogonSessions), or nil if
// they cannot be listed.
func LogonSessions() map[string]bool {
	m, err := logonSessions()
	if err != nil {
		return nil
	}
	return m
}

func logonSessions() (map[string]bool, error) {
	if err := procLsaEnumerateLogonSessions.Find(); err != nil {
		return nil, err
	}
	var count uint32
	var list *windows.LUID
	r, _, _ := procLsaEnumerateLogonSessions.Call(uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&list)))
	if st := windows.NTStatus(r); st != windows.STATUS_SUCCESS {
		return nil, fmt.Errorf("LsaEnumerateLogonSessions: %w", st)
	}
	defer procLsaFreeReturnBuffer.Call(uintptr(unsafe.Pointer(list)))
	m := make(map[string]bool, count)
	for _, l := range unsafe.Slice(list, count) {
		m[LogonKey(l)] = true
	}
	return m, nil
}

// BootKey is the volatile HKLM key that holds this boot's id. A volatile
// key lives in memory only, so it is gone after a reboot. HKLM\SOFTWARE
// lets only administrators and SYSTEM create or change keys.
const BootKey = `SOFTWARE\Zatvor\Helper\Volatile`

const (
	bootValue         = "BootID"
	regOptionVolatile = 0x1
)

// RegistryBoot is the real Clock: a random id kept in a volatile registry
// key, created on the first BootID of each boot.
type RegistryBoot struct {
	Key string // under HKLM; "" is BootKey
}

func (b RegistryBoot) key() string {
	if b.Key == "" {
		return BootKey
	}
	return b.Key
}

func (b RegistryBoot) BootID() (string, error) {
	path := b.key()
	i := strings.LastIndexByte(path, '\\')
	if i <= 0 {
		return "", fmt.Errorf("boot key %q has no parent", path)
	}
	// The parents are ordinary keys: a volatile key may sit under a
	// persistent one, not the other way round.
	pk, _, err := registry.CreateKey(registry.LOCAL_MACHINE, path[:i], registry.CREATE_SUB_KEY)
	if err != nil {
		return "", fmt.Errorf("boot key parent: %w", err)
	}
	pk.Close()
	k, err := createVolatileKey(registry.LOCAL_MACHINE, path, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return "", fmt.Errorf("boot key: %w", err)
	}
	defer k.Close()
	if id, _, err := k.GetStringValue(bootValue); err == nil && validBootID(id) {
		return id, nil
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	id := hex.EncodeToString(buf)
	if err := k.SetStringValue(bootValue, id); err != nil {
		return "", fmt.Errorf("boot key: %w", err)
	}
	return id, nil
}

func validBootID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

// createVolatileKey is RegCreateKeyEx with REG_OPTION_VOLATILE (an existing
// key is opened as it is).
func createVolatileKey(root registry.Key, path string, access uint32) (registry.Key, error) {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	if err := procRegCreateKeyExW.Find(); err != nil {
		return 0, err
	}
	var h windows.Handle
	var disp uint32
	r, _, _ := procRegCreateKeyExW.Call(uintptr(root), uintptr(unsafe.Pointer(p16)), 0, 0,
		regOptionVolatile, uintptr(access), 0, uintptr(unsafe.Pointer(&h)), uintptr(unsafe.Pointer(&disp)))
	if r != 0 {
		return 0, fmt.Errorf("RegCreateKeyEx: %w", windows.Errno(r))
	}
	return registry.Key(h), nil
}

// DeleteBootKey removes the boot key, and its parent if that is then
// empty (--cleanup). A missing key is not an error.
func (b RegistryBoot) DeleteBootKey() error {
	path := b.key()
	if err := registry.DeleteKey(registry.LOCAL_MACHINE, path); err != nil && !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return fmt.Errorf("deleting the boot key: %w", err)
	}
	i := strings.LastIndexByte(path, '\\')
	if i <= 0 {
		return nil
	}
	pk, err := registry.OpenKey(registry.LOCAL_MACHINE, path[:i], registry.QUERY_VALUE|registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return nil
	}
	info, err := pk.Stat()
	pk.Close()
	if err == nil && info.SubKeyCount == 0 && info.ValueCount == 0 {
		_ = registry.DeleteKey(registry.LOCAL_MACHINE, path[:i])
	}
	return nil
}
