# dupfinder

Finds files with identical content in a directory, then lets you keep one copy
of each and purge the rest. Runs in the terminal on Windows and Linux.

## Build

```
go build
```

To build for the other system, set `GOOS` to `linux` or `windows` first.

## Use

```
dupfinder [flags] [directory ...]
```

It searches the current directory, including subdirectories, by default.

| Flag | Effect |
| --- | --- |
| `-list` | Print duplicates and exit, without changing anything |
| `-permanent` | Delete files for good instead of using the Recycle Bin or trash |
| `-min-size N` | Ignore files smaller than N bytes (default 1, which skips empty files) |
| `-all` | Also search `.git`, `.hg`, `.svn` and `node_modules` |

## Keys

| Key | Action |
| --- | --- |
| Up/Down, PgUp/PgDn | Move |
| Tab, Left/Right | Switch between the sets and the copies in a set |
| Enter | Open a set; on a copy, keep it and mark the others to purge |
| x | Mark or unmark one copy |
| n / o | Keep the newest / oldest copy in this set |
| N / O | Keep the newest / oldest copy in every set |
| u / U | Unmark this set / everything |
| p | Purge what is marked, after you confirm |
| q | Quit |

## Safety

- Nothing is removed until you press `p` and then `y`.
- At least one copy in each set always stays.
- Just before removing a file, dupfinder hashes it and the kept copy again, and
  leaves it alone if either has changed.
- Symbolic links, extra hard links and online-only OneDrive files are skipped.
- On Linux, files on a different drive from your home trash cannot be moved
  there. They are left in place and reported; use `-permanent` for those.
