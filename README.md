# dupfinder

Finds files with identical content in a directory, then lets you keep one copy
of each and purge the rest. It can also find images that look alike, whatever
their name or file type. Runs in the terminal on Windows and Linux.

## Build

```
go build
```

To build for the other system, set `GOOS` to `linux` or `windows` first. Linux
builds need glibc; for one that runs anywhere, such as on Alpine, use
`CGO_ENABLED=0 go build -tags nodynamic`.

## Use

```
dupfinder [flags] [directory ...]
```

It searches the current directory, including subdirectories, by default.

| Flag | Effect |
| --- | --- |
| `-list` | Print duplicates and exit, without changing anything |
| `-similar` | Find images that look alike instead of identical files |
| `-match N` | How alike images must be, from 80 to 100 (default 97). Turns on `-similar` |
| `-permanent` | Delete files for good instead of using the Recycle Bin or trash |
| `-min-size N` | Ignore files smaller than N bytes (default 1, which skips empty files) |
| `-all` | Also search folders skipped by default: `.git`, `.hg`, `.svn`, `node_modules`, and Synology's `@eaDir`, `#recycle` and `#snapshot` |

## Similar images

`dupfinder -similar` compares pictures instead of bytes, so it finds the same
photo saved as HEIC and JPG, resized, recompressed or renamed. It reads JPG,
PNG, GIF, WebP, BMP, TIFF and HEIC, and allows for camera rotation in JPG and
TIFF files.

Each set lists the best image first, meaning the most pixels and then the
largest file. That is a guess about quality: a JPG export can be larger than the
HEIC original. Photos taken in a burst can also match, so press `v` to look
before purging. Raise `-match` for fewer false matches, or lower it to find more.

The selected image is shown beside the lists when the terminal is at least 100
columns wide. Press `c` to see two copies side by side at full size, and move up
and down to flip through the set. Images are drawn with colored characters, so
they are coarse: a larger window or smaller font shows more detail, and `v`
opens the real image. A terminal with 24-bit color looks best.

It does not match cropped, mirrored or recoloured versions. Animations and
multi-page TIFFs are skipped, because only the first frame could be compared.

## Keys

| Key | Action |
| --- | --- |
| Up/Down, PgUp/PgDn | Move |
| Tab, Left/Right | Switch between the sets and the copies in a set |
| Enter | Open a set; on a copy, keep it and mark the others to purge |
| x | Mark or unmark one copy |
| n / o | Keep the newest / oldest copy in this set |
| N / O | Keep the newest / oldest copy in every set |
| b / B | With `-similar`, keep the best image in this set / every set |
| c | With `-similar`, compare the selected image side by side with the one being kept |
| v | With `-similar`, open the image in its default app |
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
