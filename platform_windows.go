package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"unsafe"
)

const (
	trashSupported = true
	trashName      = "Recycle Bin"
)

var shFileOperation = syscall.NewLazyDLL("shell32.dll").NewProc("SHFileOperationW")

// shFileOpStruct mirrors SHFILEOPSTRUCTW.
type shFileOpStruct struct {
	hwnd          uintptr
	fn            uint32
	from          *uint16
	to            *uint16
	flags         uint16
	aborted       int32
	nameMappings  uintptr
	progressTitle *uint16
}

// moveToTrash sends a file, given by absolute path, to the Recycle Bin.
func moveToTrash(path string) error {
	const (
		foDelete           = 3
		fofSilent          = 0x0004
		fofNoConfirmation  = 0x0010
		fofAllowUndo       = 0x0040
		fofNoErrorUI       = 0x0400
		fofWantNukeWarning = 0x4000 // ask before deleting what cannot be recycled
	)
	from, err := syscall.UTF16FromString(path)
	if err != nil {
		return err
	}
	if len(from) > syscall.MAX_PATH {
		return errors.New("not removed, because its path is too long for the Recycle Bin")
	}
	from = append(from, 0) // the list of paths ends with a second NUL

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	op := shFileOpStruct{
		fn:    foDelete,
		from:  &from[0],
		flags: fofSilent | fofNoConfirmation | fofAllowUndo | fofNoErrorUI | fofWantNukeWarning,
	}
	code, _, _ := shFileOperation.Call(uintptr(unsafe.Pointer(&op)))
	runtime.KeepAlive(from)
	if code != 0 {
		return fmt.Errorf("could not move to the Recycle Bin (code 0x%x)", code)
	}
	if _, err := os.Lstat(path); err == nil {
		return errors.New("not removed, because the move to the Recycle Bin was cancelled")
	}
	return nil
}

// openCommand opens a file in its default app.
func openCommand(path string) *exec.Cmd {
	return exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", path)
}

// isOffline reports whether reading the file would download it, as with
// OneDrive files that are only available online.
func isOffline(info os.FileInfo) bool {
	const offline, recallOnOpen, recallOnDataAccess = 0x1000, 0x40000, 0x400000
	d, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && d.FileAttributes&(offline|recallOnOpen|recallOnDataAccess) != 0
}
