package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

const (
	trashSupported = true
	trashName      = "trash"
)

// moveToTrash moves a file, given by absolute path, to the home trash described
// by the freedesktop.org Trash specification, where file managers can restore it.
func moveToTrash(path string) error {
	data := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(data) {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		data = filepath.Join(home, ".local", "share")
	}
	files := filepath.Join(data, "Trash", "files")
	infos := filepath.Join(data, "Trash", "info")
	for _, dir := range []string{files, infos} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}

	record := fmt.Sprintf("[Trash Info]\nPath=%s\nDeletionDate=%s\n",
		(&url.URL{Path: path}).EscapedPath(), time.Now().Format("2006-01-02T15:04:05"))
	base := filepath.Base(path)
	for i := 1; ; i++ {
		name := base
		if i > 1 {
			name = fmt.Sprintf("%s.%d", base, i)
		}
		// Creating the info file exclusively reserves the name.
		info := filepath.Join(infos, name+".trashinfo")
		f, err := os.OpenFile(info, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		_, err = f.WriteString(record)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		dest := filepath.Join(files, name)
		if err == nil {
			if _, serr := os.Lstat(dest); serr == nil {
				os.Remove(info) // never overwrite a stray file already in the trash
				continue
			}
			err = os.Rename(path, dest)
		}
		if err != nil {
			os.Remove(info)
			if errors.Is(err, syscall.EXDEV) {
				return errors.New("not removed, because it is on a different drive from the trash (use -permanent)")
			}
			return err
		}
		return nil
	}
}

// openCommand opens a file in its default app.
func openCommand(path string) *exec.Cmd { return exec.Command("xdg-open", path) }

func isOffline(os.FileInfo) bool { return false }
