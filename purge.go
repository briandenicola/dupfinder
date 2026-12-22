package main

import (
	"context"
	"errors"
	"fmt"
	"os"
)

// PurgeJob removes files from one group while at least one kept copy survives.
type PurgeJob struct {
	Hash   [32]byte
	Keep   []File
	Remove []File
}

type PurgeResult struct {
	Removed []File
	Errors  []string
}

// Purge removes every file in Remove. The scan may be out of date by now, so a
// kept copy and each file to be removed are hashed again first; anything that
// changed is left alone.
func Purge(ctx context.Context, jobs []PurgeJob, remove func(string) error, done func()) PurgeResult {
	var res PurgeResult
	for _, job := range jobs {
		keeper, err := verifiedKeeper(ctx, job)
		for _, f := range job.Remove {
			if ctx.Err() != nil {
				return res
			}
			ferr := err
			if ferr == nil {
				ferr = removeVerified(ctx, job, keeper, f, remove)
			}
			if ferr != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", f.Path, ferr))
			} else {
				res.Removed = append(res.Removed, f)
			}
			done()
		}
	}
	return res
}

func verifiedKeeper(ctx context.Context, job PurgeJob) (os.FileInfo, error) {
	for _, k := range job.Keep {
		info, err := os.Lstat(k.Path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if h, err := hashFile(ctx, k.Path, -1, nil); err == nil && h == job.Hash {
			return info, nil
		}
	}
	return nil, errors.New("not removed, because the copy to keep is missing or has changed")
}

func removeVerified(ctx context.Context, job PurgeJob, keeper os.FileInfo, f File, remove func(string) error) error {
	info, err := os.Lstat(f.Path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("not removed, because it is no longer a regular file")
	}
	if os.SameFile(info, keeper) {
		return errors.New("not removed, because it is the same file as the copy to keep")
	}
	h, err := hashFile(ctx, f.Path, -1, nil)
	if err != nil {
		return err
	}
	if h != job.Hash {
		return errors.New("not removed, because it changed since the scan")
	}
	return remove(f.Path)
}
