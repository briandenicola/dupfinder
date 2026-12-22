//go:build !windows && !linux

package main

import (
	"errors"
	"os"
)

const (
	trashSupported = false
	trashName      = "trash"
)

func moveToTrash(string) error { return errors.New("no trash support on this system") }

func isOffline(os.FileInfo) bool { return false }
