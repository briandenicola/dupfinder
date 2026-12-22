//go:build !windows && !linux

package main

import (
	"errors"
	"os"
	"os/exec"
)

const (
	trashSupported = false
	trashName      = "trash"
)

func moveToTrash(string) error { return errors.New("no trash support on this system") }

func openCommand(path string) *exec.Cmd { return exec.Command("open", path) }

func isOffline(os.FileInfo) bool { return false }
