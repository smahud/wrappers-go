// Parity: common/logging_utils.py:20-86; nvidia-python/src/main.py:1165-1203; nous/src/main.py:688-700; openrouter/src/main.py:261-276 | LOG-001, LOG-002, LOG-003, LOG-004, HOT-040
//
// Package logx reproduces the Python logging set-up of the three wrappers: one root configuration
// (file handler + stdout handler, level INFO) shared by named loggers. The plain format is
// "%(asctime)s [<label or logger name>] %(message)s" with asctime "YYYY-MM-DD HH:MM:SS,mmm" local
// time; JSON mode emits {"ts","level","logger","msg"} per record with json.dumps(ensure_ascii=False)
// separators. There is deliberately NO secret-redaction layer (LOG-004): hygiene is by construction
// (callers never pass credentials); this package only offers the two helpers the original had
// (SanitizeHeaderValue and the 6-character key prefix).
package logx

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Level mirrors the Python logging numeric levels.
type Level int

// Python logging levels.
const (
	Debug    Level = 10
	Info     Level = 20
	Warning  Level = 30
	Error    Level = 40
	Critical Level = 50
)

// String returns the Python levelname.
func (l Level) String() string {
	switch {
	case l >= Critical:
		return "CRITICAL"
	case l >= Error:
		return "ERROR"
	case l >= Warning:
		return "WARNING"
	case l >= Info:
		return "INFO"
	default:
		return "DEBUG"
	}
}

// Default rotation parameters of common/logging_utils.setup_logging (LOG-003).
const (
	DefaultMaxBytes    int64 = 50 * 1024 * 1024
	DefaultBackupCount       = 3
)

// JSONEnabled implements WRAPPER_JSON_LOG parsing: value.lower() in (1, true, yes), no strip (LOG-002).
func JSONEnabled(v string) bool {
	switch strings.ToLower(v) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// Config describes the root logging set-up.
type Config struct {
	// Label is the fixed bracket text of the plain format ("nous", "openrouter"). Empty means the
	// record's logger name is used (nvidia: "%(name)s").
	Label string
	// JSON selects the JSON line format for file and stdout.
	JSON bool
	// File is the log file (LOG_FILE); FallbackFile is used when File cannot be opened.
	File         string
	FallbackFile string
	// Rotate selects RotatingFileHandler semantics (nous, openrouter); nvidia uses a plain FileHandler.
	Rotate      bool
	MaxBytes    int64
	BackupCount int
	// Stdout is the stream handler target (default os.Stdout). Nil disables it.
	Stdout io.Writer
	// Level is the root level (default Info).
	Level Level
	// Now is the clock (default time.Now).
	Now func() time.Time
}

// Root owns the handlers shared by all named loggers.
type Root struct {
	mu       sync.Mutex
	cfg      Config
	file     *os.File
	filePath string
	fileSize int64
	fileErr  error
	closed   bool
}

// Setup builds the root. It never fails: an unwritable log path falls back to FallbackFile and then to
// stdout-only logging (LOG-003: the Go port must not crash on an unwritable path).
func Setup(cfg Config) *Root {
	if cfg.Level == 0 {
		cfg.Level = Info
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	r := &Root{cfg: cfg}
	if cfg.File != "" {
		err := r.open(cfg.File, true)
		if err != nil && cfg.FallbackFile != "" {
			err = r.open(cfg.FallbackFile, false)
		}
		r.fileErr = err
	}
	return r
}

func (r *Root) open(path string, mkdir bool) error {
	if mkdir {
		dir := filepath.Dir(path)
		if dir == "" {
			dir = "."
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	size := int64(0)
	if st, err := f.Stat(); err == nil {
		size = st.Size()
	}
	r.file, r.filePath, r.fileSize = f, path, size
	return nil
}

// FilePath is the effective log file ("" when logging to stdout only).
func (r *Root) FilePath() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.filePath
}

// FileErr is the last file open error when no file could be opened (nil otherwise).
func (r *Root) FileErr() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fileErr
}

// Close closes the file handler. Later records go to stdout only.
func (r *Root) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	if r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}

// Logger returns a named logger (the Python logger name, for example "wrapper.env_reload").
func (r *Root) Logger(name string) *Logger { return &Logger{root: r, name: name} }

// Logger is a named handle. A nil *Logger discards everything.
type Logger struct {
	root *Root
	name string
}

// Discard returns a logger that drops every record.
func Discard() *Logger { return nil }

// Name returns the logger name.
func (l *Logger) Name() string {
	if l == nil {
		return ""
	}
	return l.name
}

// Debugf logs at DEBUG (dropped by the default INFO root level).
func (l *Logger) Debugf(format string, args ...interface{}) { l.log(Debug, format, args) }

// Infof logs at INFO.
func (l *Logger) Infof(format string, args ...interface{}) { l.log(Info, format, args) }

// Warnf logs at WARNING.
func (l *Logger) Warnf(format string, args ...interface{}) { l.log(Warning, format, args) }

// Errorf logs at ERROR.
func (l *Logger) Errorf(format string, args ...interface{}) { l.log(Error, format, args) }

func (l *Logger) log(level Level, format string, args []interface{}) {
	if l == nil || l.root == nil {
		return
	}
	r := l.root
	if level < r.cfg.Level {
		return
	}
	msg := format
	if len(args) > 0 {
		msg = fmt.Sprintf(format, args...)
	}
	now := r.cfg.Now()
	line := r.format(now, level, l.name, msg)
	r.emit(line)
}

// FormatPlain renders one plain record without the trailing newline.
func FormatPlain(now time.Time, label, loggerName, msg string) string {
	name := loggerName
	if label != "" {
		name = label
	}
	return asctime(now) + " [" + name + "] " + msg
}

// FormatJSON renders one JSON record exactly like JsonFormatter.format (json.dumps defaults with
// ensure_ascii=False: ", " and ": " separators, key order ts, level, logger, msg).
func FormatJSON(now time.Time, level Level, loggerName, msg string) string {
	var b strings.Builder
	b.WriteString(`{"ts": `)
	b.WriteString(pyJSONString(now.UTC().Format("2006-01-02T15:04:05Z")))
	b.WriteString(`, "level": `)
	b.WriteString(pyJSONString(level.String()))
	b.WriteString(`, "logger": `)
	b.WriteString(pyJSONString(loggerName))
	b.WriteString(`, "msg": `)
	b.WriteString(pyJSONString(msg))
	b.WriteString("}")
	return b.String()
}

func (r *Root) format(now time.Time, level Level, name, msg string) string {
	if r.cfg.JSON {
		return FormatJSON(now, level, name, msg)
	}
	return FormatPlain(now, r.cfg.Label, name, msg)
}

func asctime(t time.Time) string {
	t = t.Local()
	ms := t.Nanosecond() / int(time.Millisecond)
	return t.Format("2006-01-02 15:04:05") + "," + fmt.Sprintf("%03d", ms)
}

func (r *Root) emit(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	data := line + "\n"
	if r.file != nil && !r.closed {
		if r.cfg.Rotate && r.cfg.MaxBytes > 0 && r.cfg.BackupCount > 0 &&
			r.fileSize+int64(utf8.RuneCountInString(data)) >= r.cfg.MaxBytes {
			r.rollover()
		}
		if r.file != nil {
			if n, err := r.file.WriteString(data); err == nil {
				r.fileSize += int64(n)
			}
		}
	}
	if r.cfg.Stdout != nil {
		_, _ = io.WriteString(r.cfg.Stdout, data)
	}
}

// rollover is RotatingFileHandler.doRollover with backupCount > 0: path.(n-1) -> path.n ... path -> path.1.
func (r *Root) rollover() {
	if r.file == nil {
		return
	}
	_ = r.file.Close()
	r.file = nil
	n := r.cfg.BackupCount
	for i := n - 1; i >= 1; i-- {
		src := r.filePath + "." + strconv.Itoa(i)
		dst := r.filePath + "." + strconv.Itoa(i+1)
		if _, err := os.Stat(src); err == nil {
			_ = os.Remove(dst)
			_ = os.Rename(src, dst)
		}
	}
	dst := r.filePath + ".1"
	_ = os.Remove(dst)
	_ = os.Rename(r.filePath, dst)
	f, err := os.OpenFile(r.filePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		r.fileErr = err
		return
	}
	r.file, r.fileSize = f, 0
}

// pyJSONString is json.dumps(s, ensure_ascii=False) for a str.
func pyJSONString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s { // invalid UTF-8 becomes U+FFFD, matching a decoded Python str
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if r < 0x20 {
				b.WriteString(fmt.Sprintf(`\u%04x`, r))
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// SanitizeHeaderValue is common.middleware.sanitize_header_value: CR/LF and every control character
// 0x00-0x1f, 0x7f are removed and the result is trimmed (Python str.strip). Empty input is returned
// unchanged (LOG-004).
func SanitizeHeaderValue(v string) string {
	if v == "" {
		return v
	}
	var b strings.Builder
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimFunc(b.String(), isPySpace)
}

func isPySpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

// KeyPrefix is the telemetry identity of a credential: at most 6 characters of key material followed
// by "...", or "unknown" for an empty key (nvidia key_pool.stats, LOG-004/HOT-040).
func KeyPrefix(key string) string {
	if key == "" {
		return "unknown"
	}
	n := 0
	for i := range key {
		if n == 6 {
			return key[:i] + "..."
		}
		n++
	}
	return key + "..."
}
