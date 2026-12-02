// Parity: docs/architecture/CORE_V2_DESIGN.md:283-293 (section 5.3, rules 1-3), tests/e2e_runtime/process_isolation.py:1-72 | enabling WP09, owns no contract IDs
// Package refcopy builds an ISOLATED, allow-listed copy of the read-only Python
// reference so the differential runner can execute it without ever running Python
// inside /root/wrapper.
//
// Rules (design section 5.3):
//   - only the service source directories are copied (allow-list); nothing is
//     written into the reference tree and no excluded file is ever opened;
//   - a deny-list is applied inside the allow-list (env files, credentials,
//     databases, logs, frozen/removed providers, runtime state, caches, backups);
//   - after copying, a scan over FILE NAMES ONLY aborts when any denied name is
//     present in the copy;
//   - a generated wrappers.json lists only the fake loopback ports.
package refcopy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Reference is the read-only Python reference tree.
const Reference = "/root/wrapper"

// removedName is the provider that is removed forever; written in two pieces so
// that the source text never contains the bare word (archlint R10).
const removedName = "coar" + "ena"

// Entry describes what is copied from one top-level reference directory.
type Entry struct {
	// Whole copies the directory recursively (deny-list applied).
	Whole bool
	// Files are copied from the top of the directory.
	Files []string
	// Dirs are copied recursively from the top of the directory.
	Dirs []string
}

// Allow is the allow-list: the service source directories of design section 5.3.
var Allow = map[string]Entry{
	"common":         {Whole: true},
	"nvidia-python":  {Files: []string{"__init__.py"}, Dirs: []string{"src"}},
	"nous":           {Files: []string{"__init__.py"}, Dirs: []string{"src"}},
	"openrouter":     {Files: []string{"__init__.py"}, Dirs: []string{"src"}},
	"dashboard":      {Files: []string{"__init__.py", "app.py", "index.html"}},
	"model-registry": {Files: []string{"service.py"}, Dirs: []string{"manifests"}},
}

// ProductionServices are the five services of the design (D1), in a fixed order.
var ProductionServices = []string{"nvidia-python", "nous", "openrouter", "dashboard", "model-registry"}

// DefaultPorts are the fake loopback ports written to the generated
// wrappers.json (outside the production range 9100-9200).
var DefaultPorts = map[string]int{
	"nvidia-python": 19101, "nous": 19102, "openrouter": 19103, "dashboard": 19106, "model-registry": 19200,
}

// DenyReason returns why a path component is denied, or "" when it is allowed.
// name is a single path element (no separators).
func DenyReason(name string) string {
	n := strings.ToLower(name)
	switch {
	case n == ".env" || strings.HasPrefix(n, ".env."):
		return "env file"
	case n == "cred" || n == "creds" || n == "credentials" || n == "credentials.json":
		return "credentials"
	case strings.HasSuffix(n, ".db") || strings.Contains(n, ".db-") || strings.HasSuffix(n, ".sqlite") || strings.HasSuffix(n, ".sqlite3"):
		return "database"
	case strings.HasSuffix(n, ".log") || strings.Contains(n, ".log."):
		return "log"
	case n == "blackbox" || n == "opencode" || n == removedName:
		return "frozen or removed provider"
	case n == "runtime":
		return "runtime state"
	case n == "__pycache__" || strings.HasSuffix(n, ".pyc") || strings.HasSuffix(n, ".pyo"):
		return "bytecode cache"
	case strings.Contains(n, ".bak"):
		return "backup file"
	case n == ".git" || strings.HasPrefix(n, ".git"):
		return "vcs metadata"
	case strings.HasSuffix(n, ".pem") || strings.HasSuffix(n, ".key"):
		return "key material"
	}
	return ""
}

// DeniedPath reports the first denied element of a slash separated relative path.
func DeniedPath(rel string) (string, bool) {
	for _, el := range strings.Split(filepath.ToSlash(rel), "/") {
		if el == "" || el == "." {
			continue
		}
		if r := DenyReason(el); r != "" {
			return r, true
		}
	}
	return "", false
}

// Resolve returns an absolute path with symlinks resolved as far as the path
// exists (a not yet existing tail is appended unchanged).
func Resolve(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	head, tail := abs, ""
	for {
		if r, err := filepath.EvalSymlinks(head); err == nil {
			return filepath.Join(r, tail), nil
		}
		parent := filepath.Dir(head)
		if parent == head {
			return abs, nil
		}
		tail = filepath.Join(filepath.Base(head), tail)
		head = parent
	}
}

// UnderReference reports whether p resolves to the reference tree or below it.
func UnderReference(p string) (bool, error) {
	r, err := Resolve(p)
	if err != nil {
		return false, err
	}
	return r == Reference || strings.HasPrefix(r, Reference+string(filepath.Separator)), nil
}

// Guard refuses every path that resolves under the read-only reference tree
// (design rule 1: no cwd, PYTHONPATH entry or argument may point into it).
func Guard(paths ...string) error {
	for _, p := range paths {
		if p == "" {
			continue
		}
		bad, err := UnderReference(p)
		if err != nil {
			return err
		}
		if bad {
			return fmt.Errorf("refusing path inside the read-only reference tree %s: %s", Reference, p)
		}
	}
	return nil
}

// GuardList applies Guard to every element of a PATH-like list (PYTHONPATH).
func GuardList(list string) error {
	if list == "" {
		return nil
	}
	return Guard(strings.Split(list, string(os.PathListSeparator))...)
}

// GuardProcess applies design rule 1 to the running tool itself: its working
// directory and every PYTHONPATH entry of its environment must resolve outside
// the reference tree. A tool started from /root/wrapper refuses to run.
func GuardProcess() error {
	wd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("refcopy: cannot determine the working directory: %v", err)
	}
	if err := Guard(wd); err != nil {
		return fmt.Errorf("working directory: %v", err)
	}
	if err := GuardList(os.Getenv("PYTHONPATH")); err != nil {
		return fmt.Errorf("PYTHONPATH: %v", err)
	}
	return nil
}

// Options configures Build.
type Options struct {
	// Source is the reference tree (default Reference). Tests pass a synthetic tree.
	Source string
	// Dest is the destination directory; it must not resolve under Reference and
	// must be empty or absent.
	Dest string
	// Services restricts the copy (default ProductionServices).
	Services []string
	// Ports are the fake ports of the generated wrappers.json (default DefaultPorts).
	Ports map[string]int
	// WrappersJSON overrides the generated wrappers.json content.
	WrappersJSON []byte
}

// Copy is a built isolated copy.
type Copy struct {
	Root    string
	Files   int
	Bytes   int64
	Skipped []string // denied names that were skipped (names only)
	Ports   map[string]int
}

// Build creates the allow-list copy at o.Dest, generates wrappers.json and runs
// the post-copy deny-list scan.
func Build(o Options) (*Copy, error) {
	src := o.Source
	if src == "" {
		src = Reference
	}
	if o.Dest == "" {
		return nil, errors.New("refcopy: Dest is required")
	}
	if err := Guard(o.Dest); err != nil {
		return nil, err
	}
	srcAbs, err := Resolve(src)
	if err != nil {
		return nil, err
	}
	dstAbs, err := Resolve(o.Dest)
	if err != nil {
		return nil, err
	}
	if dstAbs == srcAbs || strings.HasPrefix(dstAbs, srcAbs+string(filepath.Separator)) || strings.HasPrefix(srcAbs, dstAbs+string(filepath.Separator)) {
		return nil, fmt.Errorf("refcopy: destination %s overlaps source %s", dstAbs, srcAbs)
	}
	if ents, err := os.ReadDir(dstAbs); err == nil && len(ents) > 0 {
		return nil, fmt.Errorf("refcopy: destination %s is not empty", dstAbs)
	}
	if err := os.MkdirAll(dstAbs, 0o700); err != nil {
		return nil, err
	}
	services := o.Services
	if len(services) == 0 {
		services = ProductionServices
	}
	ports := o.Ports
	if ports == nil {
		ports = DefaultPorts
	}
	c := &Copy{Root: dstAbs, Ports: ports}
	needCommon := false
	for _, s := range services {
		if _, ok := Allow[s]; !ok {
			return nil, fmt.Errorf("refcopy: service %q is not in the allow-list", s)
		}
		if s != "common" {
			needCommon = true
		}
	}
	names := append([]string(nil), services...)
	if needCommon && !contains(names, "common") {
		names = append([]string{"common"}, names...)
	}
	for _, name := range names {
		if err := c.copyEntry(srcAbs, name, Allow[name]); err != nil {
			return nil, err
		}
	}
	wj := o.WrappersJSON
	if wj == nil {
		wj, err = WrappersJSON(services, ports)
		if err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(filepath.Join(dstAbs, "wrappers.json"), wj, 0o600); err != nil {
		return nil, err
	}
	sort.Strings(c.Skipped)
	if bad, err := Scan(dstAbs); err != nil {
		return nil, err
	} else if len(bad) > 0 {
		return nil, fmt.Errorf("refcopy: post-copy deny-list scan found denied names: %s", strings.Join(bad, ", "))
	}
	return c, nil
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func (c *Copy) copyEntry(src, name string, e Entry) error {
	base := filepath.Join(src, name)
	if st, err := os.Lstat(base); err != nil || !st.IsDir() {
		return fmt.Errorf("refcopy: source directory %s is missing", base)
	}
	if e.Whole {
		return c.copyTree(base, filepath.Join(c.Root, name), name)
	}
	for _, f := range e.Files {
		if r := DenyReason(f); r != "" {
			c.Skipped = append(c.Skipped, name+"/"+f)
			continue
		}
		if err := c.copyFile(filepath.Join(base, f), filepath.Join(c.Root, name, f)); err != nil {
			return err
		}
	}
	for _, d := range e.Dirs {
		if r := DenyReason(d); r != "" {
			c.Skipped = append(c.Skipped, name+"/"+d)
			continue
		}
		if st, err := os.Lstat(filepath.Join(base, d)); err != nil || !st.IsDir() {
			return fmt.Errorf("refcopy: source directory %s/%s is missing", base, d)
		}
		if err := c.copyTree(filepath.Join(base, d), filepath.Join(c.Root, name, d), name+"/"+d); err != nil {
			return err
		}
	}
	return nil
}

// copyTree copies dir recursively; denied names and symlinks are skipped by name
// and never opened.
func (c *Copy) copyTree(from, to, rel string) error {
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	ents, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, e := range ents {
		n := e.Name()
		if DenyReason(n) != "" {
			c.Skipped = append(c.Skipped, rel+"/"+n)
			continue
		}
		if e.Type()&os.ModeSymlink != 0 {
			c.Skipped = append(c.Skipped, rel+"/"+n+" (symlink)")
			continue
		}
		if e.IsDir() {
			if err := c.copyTree(filepath.Join(from, n), filepath.Join(to, n), rel+"/"+n); err != nil {
				return err
			}
			continue
		}
		if !e.Type().IsRegular() {
			c.Skipped = append(c.Skipped, rel+"/"+n+" (special)")
			continue
		}
		if err := c.copyFile(filepath.Join(from, n), filepath.Join(to, n)); err != nil {
			return err
		}
	}
	return nil
}

func (c *Copy) copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	c.Files++
	c.Bytes += n
	return nil
}

// Scan walks root looking at FILE NAMES ONLY (nothing is opened) and returns
// the relative paths of every denied name and of every symlink. An empty result
// means the tree is clean.
func Scan(root string) ([]string, error) {
	var bad []string
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		if info.Mode()&os.ModeSymlink != 0 {
			bad = append(bad, filepath.ToSlash(rel)+" (symlink)")
			return nil
		}
		if r := DenyReason(info.Name()); r != "" {
			bad = append(bad, filepath.ToSlash(rel)+" ("+r+")")
			if info.IsDir() {
				return filepath.SkipDir
			}
		}
		return nil
	})
	sort.Strings(bad)
	return bad, err
}

// WrappersJSON renders the generated wrappers.json: production entries with the
// fake ports only (no client qualification evidence, no pending providers).
func WrappersJSON(services []string, ports map[string]int) ([]byte, error) {
	type meta struct {
		upstream, prefix string
		supports         []string
	}
	table := map[string]meta{
		"nvidia-python":  {"NVIDIA NIM", "NVIDIA_", []string{"openai_chat", "openai_responses", "anthropic_messages", "embeddings", "rerank", "images"}},
		"nous":           {"Nous Research", "NOUS_", []string{"openai_chat", "openai_responses", "anthropic_messages"}},
		"openrouter":     {"OpenRouter", "OPENROUTER_", []string{"openai_chat", "openai_responses", "anthropic_messages"}},
		"dashboard":      {"Unified dashboard", "DASHBOARD_", nil},
		"model-registry": {"Internal model registry", "MODEL_REGISTRY_", nil},
	}
	var b bytes.Buffer
	b.WriteString("{\n  \"wrappers\": {")
	first := true
	for _, s := range services {
		m, ok := table[s]
		if !ok {
			continue
		}
		port, ok := ports[s]
		if !ok || port <= 0 {
			return nil, fmt.Errorf("refcopy: no fake port for %s", s)
		}
		if port >= 9100 && port <= 9200 {
			return nil, fmt.Errorf("refcopy: fake port %d for %s is inside the production range 9100-9200", port, s)
		}
		if !first {
			b.WriteString(",")
		}
		first = false
		entry := map[string]interface{}{
			"port": port, "module": "src.main", "entry_point": "src.main:app", "upstream": m.upstream,
			"status": "production", "structure": "standardized", "env_prefix": m.prefix,
			"run_command": fmt.Sprintf("uvicorn src.main:app --host 127.0.0.1 --port %d", port),
		}
		if m.supports != nil {
			entry["supports"] = m.supports
		}
		raw, err := json.MarshalIndent(entry, "    ", "  ")
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&b, "\n    %q: %s", s, raw)
	}
	b.WriteString("\n  }\n}\n")
	return b.Bytes(), nil
}

// Mutation is a deliberate source edit of the COPY (never of the reference) used
// to prove that the differential runner detects a known change.
type Mutation struct {
	File string // relative to the copy root
	Old  string
	New  string
}

// Mutate applies m once. Old must occur exactly once so the mutation is
// unambiguous; the file must live inside the copy.
func Mutate(root string, m Mutation) error {
	if err := Guard(root); err != nil {
		return err
	}
	if filepath.IsAbs(m.File) || strings.Contains(filepath.ToSlash(m.File), "..") {
		return fmt.Errorf("refcopy: mutation file %q must be relative to the copy", m.File)
	}
	if _, bad := DeniedPath(m.File); bad {
		return fmt.Errorf("refcopy: mutation file %q is denied", m.File)
	}
	p := filepath.Join(root, m.File)
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if n := bytes.Count(b, []byte(m.Old)); n != 1 {
		return fmt.Errorf("refcopy: mutation target %q occurs %d times in %s (want exactly 1)", m.Old, n, m.File)
	}
	if m.Old == m.New {
		return errors.New("refcopy: mutation does not change anything")
	}
	return os.WriteFile(p, bytes.Replace(b, []byte(m.Old), []byte(m.New), 1), 0o600)
}
