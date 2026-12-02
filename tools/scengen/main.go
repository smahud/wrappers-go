// Parity: docs/architecture/CORE_V2_DESIGN.md:297-306 (section 5.5), 6.6 WP09 (make scen-gen SEED=.. N=..) | enabling WP09, owns no contract IDs
// Command scengen writes seeded scenarios as JSONL (one scenario per line).
//
// Usage:
//
//	scengen -seed 1 -n 1000 [-shard 2/8] [-out FILE]            first N of pairwise + random rows, shard i/n of them
//	scengen -seed 1 -stratified 3 [-pool 100000] [-include DIR]  at least 3 scenarios per contract id
//	scengen -dims                                                 print the dimensions and the space size
//
// The output is a pure function of the flags: the same seed gives byte-identical
// JSONL. Shards partition the sequence exactly once (by scenario id hash).
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/smahud/wrappers-go/tools/scengen/gen"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("scengen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	seed := fs.Int64("seed", 1, "seed (the output is a pure function of it)")
	n := fs.Int("n", 1000, "number of distinct scenarios in the sequence")
	shard := fs.String("shard", "", "emit only shard i/n of the sequence")
	out := fs.String("out", "", "write to FILE instead of stdout")
	strat := fs.Int("stratified", 0, "select a subset with at least K scenarios per contract id")
	pool := fs.Int("pool", 100000, "rows scanned by -stratified before targeted generation")
	dims := fs.Bool("dims", false, "print the dimensions and exit")
	stats := fs.Bool("stats", false, "print per contract id counts of -stratified to stderr")
	var include multi
	fs.Var(&include, "include", "scenario file or directory always included first by -stratified (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dims {
		for _, d := range gen.Space {
			fmt.Fprintf(stdout, "%-9s %d  %s\n", d.Name, len(d.Values), strings.Join(d.Values, " "))
		}
		fmt.Fprintf(stdout, "unconstrained space: %.3g scenarios, %d contract ids in the feature table\n", gen.SpaceSize(), len(gen.Universe()))
		return 0
	}
	si, sn, err := gen.ParseShard(*shard)
	if err != nil {
		fmt.Fprintln(stderr, "scengen:", err)
		return 2
	}
	var w io.Writer = stdout
	if *out != "" {
		f, err := os.Create(*out)
		if err != nil {
			fmt.Fprintln(stderr, "scengen:", err)
			return 2
		}
		defer f.Close()
		w = f
	}
	if *strat > 0 {
		var preset []*scenario.Scenario
		if len(include) > 0 {
			preset, err = scenario.LoadPaths(include...)
			if err != nil {
				fmt.Fprintln(stderr, "scengen:", err)
				return 2
			}
		}
		res := gen.StratifiedSubset(*seed, *strat, *pool, preset)
		bw := bufio.NewWriter(w)
		count := 0
		seen := map[string]bool{}
		emit := func(s *scenario.Scenario) error {
			if seen[s.ID] || !gen.InShard(s.ID, si, sn) {
				return nil
			}
			seen[s.ID] = true
			line, err := scenario.MarshalLine(s)
			if err != nil {
				return err
			}
			bw.Write(line)
			bw.WriteByte('\n')
			count++
			return nil
		}
		for _, s := range preset {
			if err := emit(s); err != nil {
				fmt.Fprintln(stderr, "scengen:", err)
				return 2
			}
		}
		for _, s := range res.Scenarios {
			if err := emit(s); err != nil {
				fmt.Fprintln(stderr, "scengen:", err)
				return 2
			}
		}
		if err := bw.Flush(); err != nil {
			fmt.Fprintln(stderr, "scengen:", err)
			return 2
		}
		if *stats {
			ids := make([]string, 0, len(res.Counts))
			for id := range res.Counts {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			for _, id := range ids {
				fmt.Fprintf(stderr, "%s %d\n", id, res.Counts[id])
			}
		}
		fmt.Fprintf(stderr, "scengen: %d scenarios, %d contract ids, %d unreachable\n", count, len(res.Counts), len(res.Unreachable))
		if len(res.Unreachable) > 0 {
			fmt.Fprintln(stderr, "scengen: unreachable ids:", strings.Join(res.Unreachable, " "))
			return 1
		}
		return 0
	}
	count, err := gen.WriteJSONL(w, *seed, *n, si, sn)
	if err != nil {
		fmt.Fprintln(stderr, "scengen:", err)
		return 2
	}
	fmt.Fprintf(stderr, "scengen: seed %d: %d scenarios written (shard %d/%d of %d)\n", *seed, count, si, sn, *n)
	return 0
}
