// Parity: tests/e2e_runtime/process_isolation.py:63-72 (stop_process), tests/e2e_runtime/run_runtime_e2e.py (subprocess services) | DEPLOY-007, CONTRACT-051
package isolation

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ReferenceRoot is the read-only Python reference tree. No process may run in
// it, load code from it or receive a path inside it.
const ReferenceRoot = "/root/wrapper"

// GuardReference refuses any path that resolves (after symlinks) under
// ReferenceRoot.
func GuardReference(paths ...string) error {
	for _, p := range paths {
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return err
		}
		if r, err := filepath.EvalSymlinks(abs); err == nil {
			abs = r
		}
		if abs == ReferenceRoot || strings.HasPrefix(abs, ReferenceRoot+string(filepath.Separator)) {
			return fmt.Errorf("refusing path inside the read-only reference tree: %s", p)
		}
	}
	return nil
}

// SyncBuffer is a goroutine-safe bytes.Buffer used for child output.
type SyncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

// Write implements io.Writer.
func (s *SyncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// String returns everything written so far.
func (s *SyncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// Spec describes a child process.
type Spec struct {
	Bin  string
	Args []string
	// Env is the isolated environment (required: nothing is inherited).
	Env *Env
	// ExtraEnv adds variables for this child only.
	ExtraEnv map[string]string
	// PortFlag, when set (for example "--port"), makes Start pick a free port
	// and append "<PortFlag> <port>" to Args.
	PortFlag string
	// Host is the bind host reported in URL (default 127.0.0.1).
	Host string
	// Dir is the working directory (default Env.Dir).
	Dir string
	// StopTimeout is how long Stop waits after SIGTERM before SIGKILL (default 15 s).
	StopTimeout time.Duration
}

// Proc is a running child.
type Proc struct {
	Port   int
	URL    string
	Dir    string
	Stdout *SyncBuffer
	Stderr *SyncBuffer

	cmd      *exec.Cmd
	stopWait time.Duration
	done     chan struct{}
	exit     int
	waitErr  error
	stopOnce sync.Once
}

// Start launches the child with an allow-listed environment.
func Start(sp Spec) (*Proc, error) {
	if sp.Env == nil {
		return nil, errors.New("isolation: Spec.Env is required (nothing is inherited from the parent)")
	}
	dir := sp.Dir
	if dir == "" {
		dir = sp.Env.Dir
	}
	guard := []string{sp.Bin, dir}
	for _, a := range sp.Args {
		if strings.HasPrefix(a, "/") {
			guard = append(guard, a)
		}
	}
	for _, v := range sp.Env.Environ() {
		if i := strings.IndexByte(v, '='); i > 0 && strings.HasPrefix(v[i+1:], "/") {
			guard = append(guard, v[i+1:])
		}
	}
	for _, v := range sp.ExtraEnv {
		if strings.HasPrefix(v, "/") {
			guard = append(guard, v)
		}
	}
	if err := GuardReference(guard...); err != nil {
		return nil, err
	}
	args := append([]string(nil), sp.Args...)
	p := &Proc{Dir: dir, Stdout: &SyncBuffer{}, Stderr: &SyncBuffer{}, done: make(chan struct{}), stopWait: sp.StopTimeout}
	if p.stopWait <= 0 {
		p.stopWait = 15 * time.Second
	}
	host := sp.Host
	if host == "" {
		host = "127.0.0.1"
	}
	if sp.PortFlag != "" {
		port, err := FreePort()
		if err != nil {
			return nil, err
		}
		p.Port = port
		args = append(args, sp.PortFlag, strconv.Itoa(port))
		p.URL = fmt.Sprintf("http://%s:%d", host, port)
	}
	env := sp.Env.Map()
	for k, v := range sp.ExtraEnv {
		env[k] = v
	}
	merged := &Env{Dir: sp.Env.Dir, vars: env}
	p.cmd = exec.Command(sp.Bin, args...)
	p.cmd.Dir = dir
	p.cmd.Env = merged.Environ()
	p.cmd.Stdout, p.cmd.Stderr = p.Stdout, p.Stderr
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		defer close(p.done)
		err := p.cmd.Wait()
		p.waitErr = err
		if p.cmd.ProcessState != nil {
			p.exit = p.cmd.ProcessState.ExitCode()
		}
	}()
	return p, nil
}

// PID is the child's process id.
func (p *Proc) PID() int { return p.cmd.Process.Pid }

// Log returns stdout and stderr captured so far (for the secret scanner).
func (p *Proc) Log() string { return p.Stdout.String() + p.Stderr.String() }

// WaitReady polls URL+path until it answers 200 or the timeout passes. A child
// that exits meanwhile fails fast.
func (p *Proc) WaitReady(path string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	c := &http.Client{Timeout: time.Second}
	for {
		select {
		case <-p.done:
			return fmt.Errorf("child exited with code %d before becoming ready: %s", p.exit, p.Log())
		default:
		}
		resp, err := c.Get(p.URL + path)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("child not ready within %s", timeout)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Signal sends sig to the child.
func (p *Proc) Signal(sig os.Signal) error { return p.cmd.Process.Signal(sig) }

// Wait waits for the child to exit and returns its exit code.
func (p *Proc) Wait(timeout time.Duration) (int, error) {
	select {
	case <-p.done:
		return p.exit, nil
	case <-time.After(timeout):
		return -1, fmt.Errorf("child still running after %s", timeout)
	}
}

// Stop sends SIGTERM, waits StopTimeout, then SIGKILLs. It is idempotent and
// always reaps the child; the exit code is -1 when the child had to be killed.
func (p *Proc) Stop() int {
	p.stopOnce.Do(func() {
		select {
		case <-p.done:
			return
		default:
		}
		_ = p.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-p.done:
		case <-time.After(p.stopWait):
			_ = p.cmd.Process.Kill()
			<-p.done
			p.exit = -1
		}
	})
	<-p.done
	return p.exit
}
