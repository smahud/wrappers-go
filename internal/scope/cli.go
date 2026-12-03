// Parity: common/wrapper_scope.py:105-141; install.sh:40-45 | DEPLOY-005, CONTRACT-001

package scope

import (
	"fmt"
	"io"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// cliOpts are the parsed command-line options of wrapper_scope.py.
type cliOpts struct {
	repo             string
	wrappers         []string
	wrappersSet      bool
	inferenceOnly    bool
	includeDashboard bool
	format           string
}

const cliProg = "wrapper-scope"

const cliUsage = "usage: " + cliProg + " [-h] [--repo-dir REPO_DIR] [--wrapper WRAPPER] [--inference-only]\n" +
	"                     [--include-dashboard] [--format {names,install,json}]"

var cliLongOpts = []string{"--repo-dir", "--wrapper", "--inference-only", "--include-dashboard", "--format", "--help"}

// resolveOpt expands an argparse-style unique prefix of a long option.
func resolveOpt(name string) (string, error) {
	for _, o := range cliLongOpts {
		if o == name {
			return o, nil
		}
	}
	var hits []string
	for _, o := range cliLongOpts {
		if strings.HasPrefix(o, name) {
			hits = append(hits, o)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return "", fmt.Errorf("unrecognized arguments: %s", name)
	}
	return "", fmt.Errorf("ambiguous option: %s could match %s", name, strings.Join(hits, ", "))
}

// parseArgs mirrors the argparse parser: --flag VALUE or --flag=VALUE, repeatable --wrapper, unique prefixes.
// help is true when -h/--help was requested.
func parseArgs(args []string, defaultRepo string) (o cliOpts, help bool, err error) {
	o = cliOpts{repo: defaultRepo, format: "names"}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-h" {
			return o, true, nil
		}
		if !strings.HasPrefix(a, "--") {
			return o, false, fmt.Errorf("unrecognized arguments: %s", a)
		}
		name, val, hasVal := a, "", false
		if eq := strings.IndexByte(a, '='); eq >= 0 {
			name, val, hasVal = a[:eq], a[eq+1:], true
		}
		opt, rerr := resolveOpt(name)
		if rerr != nil {
			return o, false, rerr
		}
		takesValue := opt == "--repo-dir" || opt == "--wrapper" || opt == "--format"
		if takesValue && !hasVal {
			if i+1 >= len(args) || (strings.HasPrefix(args[i+1], "-") && args[i+1] != "-") {
				return o, false, fmt.Errorf("argument %s: expected one argument", opt)
			}
			i++
			val = args[i]
		}
		if !takesValue && hasVal {
			return o, false, fmt.Errorf("argument %s: ignored explicit argument %q", opt, val)
		}
		switch opt {
		case "--help":
			return o, true, nil
		case "--repo-dir":
			o.repo = val
		case "--wrapper":
			o.wrappers = append(o.wrappers, val)
			o.wrappersSet = true
		case "--inference-only":
			o.inferenceOnly = true
		case "--include-dashboard":
			o.includeDashboard = true
		case "--format":
			if val != "names" && val != "install" && val != "json" {
				return o, false, fmt.Errorf("argument --format: invalid choice: '%s' (choose from 'names', 'install', 'json')", val)
			}
			o.format = val
		}
	}
	return o, false, nil
}

// Main is the wrapper-scope command: it prints the selected service names / install lines / JSON to stdout, one
// "[wrapper-scope] <name>: pending/frozen; ..." line per frozen wrapper to stderr, and returns 0, or 2 after a
// "[wrapper-scope][ERROR] <msg>" line (any scope error) or a usage error. defaultRepo is the --repo-dir default.
func Main(args []string, defaultRepo string, stdout, stderr io.Writer) int {
	o, help, perr := parseArgs(args, defaultRepo)
	if perr != nil {
		fmt.Fprint(stderr, cliUsage)
		fmt.Fprintf(stderr, "%s: error: %v\n", cliProg, perr)
		return 2
	}
	if help {
		fmt.Fprint(stdout, cliUsage)
		return 0
	}
	if err := runSelection(o, stdout, stderr); err != nil {
		fmt.Fprintf(stderr, "[wrapper-scope][ERROR] %s\n", err.Error())
		return 2
	}
	return 0
}

type selected struct {
	name string
	obj  *jsonedit.Obj
}

func runSelection(o cliOpts, stdout, stderr io.Writer) error {
	if o.includeDashboard && o.inferenceOnly {
		return fail("dashboard is a control service, not an inference wrapper")
	}
	src := New(o.repo)
	var requested []string
	if o.wrappersSet {
		requested = o.wrappers
	}
	var sel []selected
	if o.includeDashboard {
		services, err := src.SelectServices(requested)
		if err != nil {
			return err
		}
		for _, s := range services {
			sel = append(sel, selected{s.Name, s.Obj})
		}
	} else {
		w, err := src.Load()
		if err != nil {
			return err
		}
		names, err := w.SelectWrappers(requested, !o.inferenceOnly)
		if err != nil {
			return err
		}
		for _, n := range names {
			e, _ := w.Get(n)
			sel = append(sel, selected{n, e.Obj})
		}
	}
	w, err := src.Load()
	if err != nil {
		return err
	}
	for _, name := range w.Frozen() {
		fmt.Fprintf(stderr, "[wrapper-scope] %s: pending/frozen; excluded without accessing provider files\n", name)
	}
	switch o.format {
	case "json":
		var b strings.Builder
		b.WriteByte('{')
		for i, s := range sel {
			if i > 0 {
				b.WriteString(", ")
			}
			key, _ := jsonedit.Marshal(s.name, jsonedit.PyDefault)
			val, err := s.obj.Encode(jsonedit.PyDefault)
			if err != nil {
				return fail("cannot encode wrapper metadata for %s", s.name)
			}
			b.Write(key)
			b.WriteString(": ")
			b.Write(val)
		}
		b.WriteString("}\n")
		_, _ = io.WriteString(stdout, b.String())
	case "install":
		ordered := make([]selected, 0, len(sel))
		for _, s := range sel {
			if s.name == Registry {
				ordered = append(ordered, s)
			}
		}
		for _, s := range sel {
			if s.name != Registry {
				ordered = append(ordered, s)
			}
		}
		// Python prints line by line, so lines before a bad port are already out when the error is raised.
		for _, s := range ordered {
			port, ok := PortOK(s.obj)
			if !ok {
				return fail("invalid service port for %s", s.name)
			}
			// Use module field from wrappers.json as the directory path (e.g., "cmd/nvidia-python")
			// This matches the Go monorepo structure where source is under cmd/<service>/
			module, _ := s.obj.Str("module")
			if module == "" {
				module = s.name // fallback to name if module not set
			}
			fmt.Fprintf(stdout, "%s|%s|wrapper-%s.service|http://127.0.0.1:%d/health\n", s.name, module, s.name, port)
		}
	default:
		for _, s := range sel {
			fmt.Fprintln(stdout, s.name)
		}
	}
	return nil
}
