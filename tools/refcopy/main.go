// Parity: docs/architecture/CORE_V2_DESIGN.md:283-293 (section 5.3) | enabling WP09, owns no contract IDs
// Command refcopy builds the isolated allow-list copy of the Python reference.
//
// Usage:
//
//	refcopy -dest DIR [-source /root/wrapper] [-services a,b] [-mutate FILE:OLD=>NEW]
//	refcopy -scan DIR
//
// -scan walks DIR looking at file names only and exits 1 when a denied name is
// present. Exit status 2 is a usage or guard error.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/smahud/wrappers-go/tools/refcopy/refcopy"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("refcopy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dest := fs.String("dest", "", "destination directory (must be outside the reference tree)")
	source := fs.String("source", refcopy.Reference, "reference tree to copy from (read only)")
	services := fs.String("services", "", "comma separated services (default all five)")
	scan := fs.String("scan", "", "scan DIR for denied names and exit")
	mutate := fs.String("mutate", "", "apply FILE:OLD=>NEW to the copy after building it")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := refcopy.GuardProcess(); err != nil {
		fmt.Fprintln(stderr, "refcopy:", err)
		return 2
	}
	if *scan != "" {
		bad, err := refcopy.Scan(*scan)
		if err != nil {
			fmt.Fprintln(stderr, "refcopy:", err)
			return 2
		}
		for _, b := range bad {
			fmt.Fprintln(stdout, "DENIED", b)
		}
		if len(bad) > 0 {
			return 1
		}
		fmt.Fprintln(stdout, "clean")
		return 0
	}
	if *dest == "" {
		fmt.Fprintln(stderr, "refcopy: -dest is required")
		return 2
	}
	o := refcopy.Options{Source: *source, Dest: *dest}
	if *services != "" {
		o.Services = strings.Split(*services, ",")
	}
	c, err := refcopy.Build(o)
	if err != nil {
		fmt.Fprintln(stderr, "refcopy:", err)
		return 2
	}
	if *mutate != "" {
		m, err := parseMutation(*mutate)
		if err == nil {
			err = refcopy.Mutate(c.Root, m)
		}
		if err != nil {
			fmt.Fprintln(stderr, "refcopy:", err)
			return 2
		}
	}
	fmt.Fprintf(stdout, "copy %s: %d files, %d bytes, %d denied names skipped\n", c.Root, c.Files, c.Bytes, len(c.Skipped))
	return 0
}

func parseMutation(s string) (refcopy.Mutation, error) {
	i := strings.Index(s, ":")
	j := strings.Index(s, "=>")
	if i <= 0 || j < i {
		return refcopy.Mutation{}, fmt.Errorf("mutation must be FILE:OLD=>NEW, got %q", s)
	}
	return refcopy.Mutation{File: s[:i], Old: s[i+1 : j], New: s[j+2:]}, nil
}
