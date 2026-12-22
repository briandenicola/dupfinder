// Command dupfinder finds duplicate files and lets you keep one copy of each
// and purge the rest.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"

	tea "github.com/charmbracelet/bubbletea"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "dupfinder:", err)
		os.Exit(1)
	}
}

func run() error {
	var opts ScanOptions
	flag.Int64Var(&opts.MinSize, "min-size", 1, "ignore files smaller than this many `bytes`")
	flag.BoolVar(&opts.All, "all", false, "also search folders that are skipped by default, such as .git, node_modules and @eaDir")
	flag.BoolVar(&opts.Similar, "similar", false, "find images that look alike, whatever their name, format, size or quality")
	flag.Float64Var(&opts.MinMatch, "match", defaultMinMatch, "how alike images must be, as a `percentage` from 80 to 100; turns on -similar")
	list := flag.Bool("list", false, "print duplicates and exit, without changing anything")
	permanent := flag.Bool("permanent", false, "delete files permanently instead of using the "+trashName)
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Usage: dupfinder [flags] [directory ...]\n\n"+
			"Finds files with identical content, or images that look alike with -similar.\nSearches the current directory by default.\n\nFlags:\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "match" {
			opts.Similar = true // it means nothing otherwise
		}
	})
	if !(opts.MinMatch >= 80 && opts.MinMatch <= 100) {
		return errors.New("-match must be from 80 to 100")
	}
	opts.Roots = flag.Args()
	if len(opts.Roots) == 0 {
		opts.Roots = []string{"."}
	}
	for _, r := range opts.Roots {
		if _, err := resolveRoot(r); err != nil {
			return err
		}
	}
	if *list {
		return printList(opts)
	}
	if !trashSupported && !*permanent {
		return errors.New("moving files to the trash is not supported on this system; use -permanent to delete them, or -list to only look")
	}
	_, err := tea.NewProgram(newModel(opts, *permanent), tea.WithAltScreen()).Run()
	return err
}

func printList(opts ScanOptions) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	res, err := Scan(ctx, opts, &Progress{})
	if err != nil {
		return err
	}
	var wasted int64
	for _, g := range res.Groups {
		if opts.Similar {
			fmt.Printf("%d similar images, best first\n", len(g.Files))
		} else {
			fmt.Printf("%d copies, %s each\n", len(g.Files), humanSize(g.Files[0].Size))
		}
		for _, f := range g.Files {
			fmt.Printf("  %s%s\n", imageDetails(opts, f), clean(f.Path))
		}
		fmt.Println()
		wasted += g.Wasted()
	}
	fmt.Printf("%d sets in %d files. Keeping one of each would free %s.\n", len(res.Groups), res.Files, humanSize(wasted))
	for _, e := range res.Errors {
		fmt.Fprintln(os.Stderr, "not compared:", clean(e))
	}
	return nil
}
