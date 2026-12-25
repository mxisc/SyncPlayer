package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syncplayer/internal/library"
	"syscall"
	"unsafe"

	"github.com/wailsapp/wails/v2/pkg/options"
	"golang.org/x/sys/windows"
)

const (
	singleInstanceID               = "syncplayer-single-instance-v1"
	wmCopyData                     = 0x004A
	wmCopyDataSingleInstance       = 1542
)

var (
	launchFindWindowW = mainUser32.NewProc("FindWindowW")
	launchSendMessage = mainUser32.NewProc("SendMessageW")
)

func resolveLaunchMedia(args []string, workingDir string) string {
	for _, raw := range args {
		candidate := strings.TrimSpace(raw)
		candidate = strings.Trim(candidate, `"`)
		if candidate == "" || strings.HasPrefix(candidate, "-") {
			continue
		}
		if !filepath.IsAbs(candidate) && workingDir != "" {
			candidate = filepath.Join(workingDir, candidate)
		}
		candidate = filepath.Clean(candidate)
		info, err := os.Stat(candidate)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if !library.IsMedia(candidate) {
			continue
		}
		return candidate
	}
	return ""
}

type copyDataStruct struct {
	dwData uintptr
	cbData uint32
	lpData uintptr
}

func forwardToRunningInstance(uniqueID string, args []string) bool {
	id := "wails-app-" + uniqueID
	classPtr, err := syscall.UTF16PtrFromString(id + "-sic")
	if err != nil {
		return false
	}
	winPtr, err := syscall.UTF16PtrFromString(id + "-siw")
	if err != nil {
		return false
	}
	hwnd, _, _ := launchFindWindowW.Call(uintptr(unsafe.Pointer(classPtr)), uintptr(unsafe.Pointer(winPtr)))
	if hwnd == 0 {
		return false
	}
	wd, err := os.Getwd()
	if err != nil {
		return false
	}
	payload, err := json.Marshal(options.SecondInstanceData{
		Args:             args,
		WorkingDirectory: wd,
	})
	if err != nil {
		return false
	}
	utf16, err := syscall.UTF16FromString(string(payload))
	if err != nil {
		return false
	}
	cds := copyDataStruct{
		dwData: wmCopyDataSingleInstance,
		cbData: uint32(len(utf16) * 2),
		lpData: uintptr(unsafe.Pointer(&utf16[0])),
	}
	launchSendMessage.Call(hwnd, wmCopyData, 0, uintptr(unsafe.Pointer(&cds)))
	runtime.KeepAlive(utf16)
	return true
}

// Keep golang.org/x/sys/windows imported cleanly if unused elsewhere in this file.
var _ = windows.ERROR_ALREADY_EXISTS
