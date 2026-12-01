// Parity: nvidia-python/src/key_pool.py:246-282; openrouter/src/key_pool.py:151-177; nous/src/main.py:253-262 | KEYPOOL-001, KEYPOOL-002, KEYPOOL-003, CONTRACT-015
package keypool

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/errclass"
)

// Config carries the injectable environment of a pool. The zero value uses the
// wall clock, the real sleeper, no environment and no logging.
type Config struct {
	// LookupEnv is the call-time environment (LOAD_SHEDDING_ENABLED,
	// INFLIGHT_SOFT_CAP, KEY_COOLDOWN_MAX_SEC, hint lists...). The pool never
	// reads the process environment (archlint R6).
	LookupEnv errclass.EnvFunc
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Sleep is the NVIDIA wait; nil means a ctx/abort-aware timer.
	Sleep SleepFunc
	// Logf receives the original's log lines ("info" or "warning"); nil discards them.
	Logf func(level, msg string)
}

func (c *Config) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Config) sleep() SleepFunc {
	if c.Sleep != nil {
		return c.Sleep
	}
	return realSleep
}

func (c *Config) log(level, msg string) {
	if c.Logf != nil {
		c.Logf(level, msg)
	}
}

// ErrBadSetting reports an environment value the original would have crashed on.
var ErrBadSetting = errors.New("keypool: invalid integer/float setting")

// NvidiaSettings are the limits NvidiaPool.load_from_env derives from the environment.
type NvidiaSettings struct {
	SoftLimit     int     // NVIDIA_SOFT_LIMIT_RPM | SOFT_LIMIT_RPM (30)
	HardLimit     int     // NVIDIA_HARD_LIMIT_RPM | HARD_LIMIT_RPM (40)
	QueueLimit    float64 // QUEUE_LIMIT (4); admit interval = 1/QueueLimit
	MaxQueueSize  int     // MAX_QUEUE_SIZE (500)
	PacingMaxWait float64 // PACING_MAX_WAIT seconds (120)
}

// DefaultNvidiaSettings are the class defaults before any environment is read.
func DefaultNvidiaSettings() NvidiaSettings {
	return NvidiaSettings{SoftLimit: 30, HardLimit: 40, QueueLimit: 4, MaxQueueSize: 500, PacingMaxWait: 120}
}

// NvidiaSettingsFromEnv mirrors the limit reads of NvidiaPool.load_from_env.
func NvidiaSettingsFromEnv(env errclass.EnvFunc) (NvidiaSettings, error) {
	s := DefaultNvidiaSettings()
	var ok bool
	if s.SoftLimit, ok = errclass.EnvIntChain(env, 30, "NVIDIA_SOFT_LIMIT_RPM", "SOFT_LIMIT_RPM"); !ok {
		return s, ErrBadSetting
	}
	if s.HardLimit, ok = errclass.EnvIntChain(env, 40, "NVIDIA_HARD_LIMIT_RPM", "HARD_LIMIT_RPM"); !ok {
		return s, ErrBadSetting
	}
	if env != nil {
		if v, set := env("QUEUE_LIMIT"); set {
			f, ok := parseFloat(v)
			if !ok {
				return s, ErrBadSetting
			}
			s.QueueLimit = f
		}
	}
	if s.MaxQueueSize, ok = errclass.EnvIntChain(env, 500, "MAX_QUEUE_SIZE"); !ok {
		return s, ErrBadSetting
	}
	w, ok := errclass.EnvIntChain(env, 120, "PACING_MAX_WAIT")
	if !ok {
		return s, ErrBadSetting
	}
	s.PacingMaxWait = float64(w)
	return s, nil
}

// PoolSettings are the limits of an OpenRouter or Nous pool.
type PoolSettings struct {
	SoftLimit int // OpenRouter only (no soft limit concept in Nous)
	HardLimit int
}

// OpenRouterSettingsFromEnv mirrors OpenRouter KeyPool.load_from_env (30 / 60).
func OpenRouterSettingsFromEnv(env errclass.EnvFunc) (PoolSettings, error) {
	s := PoolSettings{SoftLimit: 30, HardLimit: 60}
	var ok bool
	if s.SoftLimit, ok = errclass.EnvIntChain(env, 30, "OPENROUTER_SOFT_LIMIT_RPM", "SOFT_LIMIT_RPM"); !ok {
		return s, ErrBadSetting
	}
	if s.HardLimit, ok = errclass.EnvIntChain(env, 60, "OPENROUTER_HARD_LIMIT_RPM", "HARD_LIMIT_RPM"); !ok {
		return s, ErrBadSetting
	}
	return s, nil
}

// NousSettingsFromEnv mirrors Nous KeyPool: hard limit only (60).
func NousSettingsFromEnv(env errclass.EnvFunc) (PoolSettings, error) {
	s := PoolSettings{HardLimit: 60}
	var ok bool
	if s.HardLimit, ok = errclass.EnvIntChain(env, 60, "NOUS_HARD_LIMIT_RPM", "HARD_LIMIT_RPM"); !ok {
		return s, ErrBadSetting
	}
	return s, nil
}

func parseFloat(s string) (float64, bool) {
	s = errclass.PyStrip(s)
	if s == "" || strings.ContainsAny(s, "xXpP_") {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return f, true
}
