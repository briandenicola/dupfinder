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
	flag.BoolVar(&opts.All, "all", false, "also search .git, .hg, .svn and node_modules")
	list := flag.Bool("list", false, "print duplicates and exit, without changing anything")
	permanent := flag.Bool("permanent", false, "delete files permanently instead of using the "+trashName)
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Usage: dupfinder [flags] [directory ...]\n\n"+
			"Finds files with identical content. Searches the current directory by default.\n\nFlags:\n")
		flag.PrintDefaults()
	}
	flag.Parse()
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
		fmt.Printf("%d copies, %s each\n", len(g.Files), humanSize(g.Size))
		for _, f := range g.Files {
			fmt.Printf("  %s\n", clean(f.Path))
		}
		fmt.Println()
		wasted += g.Wasted()
	}
	fmt.Printf("%d duplicate sets in %d files. Keeping one of each would free %s.\n", len(res.Groups), res.Files, humanSize(wasted))
	for _, e := range res.Errors {
		fmt.Fprintln(os.Stderr, "could not read:", clean(e))
	}
	return nil
}
