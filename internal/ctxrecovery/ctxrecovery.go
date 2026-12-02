// Parity: common/context_recovery.py:1-260 | RESPONSES-026, RESPONSES-027, RESPONSES-028, RESPONSES-031
//
// Package ctxrecovery is the pure decision half of bounded context-limit recovery: it recognises an explicit upstream
// token-limit rejection (status gate, body decoding, message patterns, number syntax, provider structured fields),
// plans the one permitted repair (reduce a single output-limit field) and tracks the per-request one-repair state.
// It performs no I/O and has no goroutine: the retry loop itself lives in the proxy core (WP16), which feeds every
// upstream 400/413/422 through State.Observe. No token estimate, model substitution, history deletion or stream replay
// is ever made, and the caller's payload object is never mutated.
package ctxrecovery

import (
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
)

// Num is an optional integer (Python int | None). A value is "truthy" when it is set and not zero.
type Num struct {
	V   int64
	Set bool
}

// Truthy is Python truthiness of an int | None.
func (n Num) Truthy() bool { return n.Set && n.V != 0 }

func pos(v int64, ok bool) Num {
	if !ok {
		return Num{}
	}
	return Num{V: v, Set: true}
}

// or is Python's `a or b` over int | None.
func (n Num) or(b Num) Num {
	if n.Truthy() {
		return n
	}
	return b
}

// Evidence is ContextLimitEvidence. Numbers beyond int64 saturate at math.MaxInt64 (the reference has unbounded ints;
// the number syntax admits up to 33 digits).
type Evidence struct {
	ContextWindow   Num
	InputTokens     Num
	MaxOutputTokens Num
}

// JSON is dataclasses.asdict(evidence) as JSON (None -> null), the shape persisted by the model store.
func (e Evidence) JSON() []byte {
	f := func(n Num) string {
		if !n.Set {
			return "null"
		}
		return strconv.FormatInt(n.V, 10)
	}
	return []byte(`{"context_window": ` + f(e.ContextWindow) + `, "input_tokens": ` + f(e.InputTokens) +
		`, "max_output_tokens": ` + f(e.MaxOutputTokens) + `}`)
}

// OutputFields are the three output-limit fields, in the order the reference checks them.
var OutputFields = []string{"max_tokens", "max_completion_tokens", "max_output_tokens"}

const textLimit = 16000

var (
	patContext = seq(alt(lit("maximum"), lit("max")), spaces(1), lit("context"), spaces(1), alt(lit("length"), lit("window")),
		opt(seq(spaces(1), alt(lit("is"), lit("of")))), spaces(0), opt(oneOf(":=")), spaces(0), number(0))

	patInput1 = seq(number(0), spaces(1), opt(seq(lit("token"), opt(lit("s")), spaces(1))),
		alt(seq(lit("in "), opt(lit("the ")), alt(lit("messages"), lit("prompt"), lit("input"))), lit("input tokens"), lit("prompt tokens")))

	patInput2 = seq(alt(lit("input"), lit("prompt"), lit("messages")), spaces(1), opt(seq(lit("token"), spaces(1))),
		alt(lit("count"), lit("length"), lit("tokens")), spaces(0), opt(alt(lit("is"), lit("are"), lit(":"), lit("="))), spaces(0), number(0))

	patTooLong = seq(lit("prompt is too long:"), spaces(0), number(0), spaces(0), lit("token"), opt(lit("s")), spaces(0),
		lit(">"), spaces(0), number(1))

	patSum = seq(alt(lit("input length"), lit("input tokens")), lazyAny(), lit("max_tokens"), lazyAny(), lit("context "),
		alt(lit("limit"), lit("length")), lazyAny(), lit(":"), spaces(0), number(0), spaces(0), lit("+"), spaces(0), number(1),
		spaces(0), lit(">"), spaces(0), number(2))

	patOutput1 = seq(alt(lit("max_tokens"), lit("max_completion_tokens"), lit("max_output_tokens")),
		run(func(r rune) bool { return pySpace(r) || r == '\'' || r == '"' || r == '`' }, 0),
		alt(seq(alt(lit("must be"), lit("must have"), lit("should be")), spaces(0),
			alt(lit("less than or equal to"), lit("at most"), lit("<="), lit("≤"))),
			lit("is limited to"), lit("cannot exceed"), lit("must not exceed")),
		spaces(0), number(0))

	patOutput2 = seq(lit("maximum "), alt(lit("output"), lit("completion")), lit(" "), alt(lit("tokens"), lit("length")),
		opt(seq(spaces(1), alt(lit("is"), lit("of")))), spaces(0), opt(oneOf(":=")), spaces(0), number(0))

	reDefinite = regexp.MustCompile(`(?i)context (?:length|window|limit).*exceed|prompt is too long`)
)

// atoi converts the digits of a captured number (commas already removed), saturating at math.MaxInt64.
func atoi(digits string) int64 {
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return math.MaxInt64
	}
	return n
}

// find is _number: group 1 of the first match as an integer, or unset.
func find(m matcher, text string) Num {
	st, ok := search(m, text)
	if !ok {
		return Num{}
	}
	return Num{V: atoi(st.capture(0)), Set: true}
}

// ParseContextError is parse_context_error for a response body: nil evidence unless status is 400, 413 or 422 and the
// body (decoded as JSON, or as plain message text when it is not JSON) describes an explicit context or output limit
// violation. A JSON body that is not an object yields nothing.
func ParseContextError(status int, body []byte) (Evidence, bool) {
	return parseText(status, string(body))
}

func gateStatus(status int) bool { return status == 400 || status == 413 || status == 422 }

func parseText(status int, text string) (Evidence, bool) {
	if !gateStatus(status) {
		return Evidence{}, false
	}
	o, err := jsonedit.Parse([]byte(text))
	if err != nil {
		if errors.Is(err, jsonedit.ErrNotObject) {
			return Evidence{}, false
		}
		o = jsonedit.NewObj() // {'message': str(error)}
		_ = o.Set("message", text)
	}
	return parseObj(status, o)
}

// ParseContextErrorObj is parse_context_error for an already decoded error object.
func ParseContextErrorObj(status int, o *jsonedit.Obj) (Evidence, bool) {
	if !gateStatus(status) || o == nil {
		return Evidence{}, false
	}
	return parseObj(status, o)
}

func parseObj(status int, errObj *jsonedit.Obj) (Evidence, bool) {
	if raw, ok := errObj.Get("detail"); ok {
		if items, isArr := arrayOf(raw); isArr {
			if caps := validationCaps(items); len(caps) > 0 {
				min := caps[0]
				for _, c := range caps[1:] {
					if c < min {
						min = c
					}
				}
				return Evidence{MaxOutputTokens: Num{V: min, Set: true}}, true
			}
		}
	}
	detail := errObj
	if raw, ok := errObj.Get("error"); ok {
		if d, isObj := objOf(raw); isObj {
			detail = d
		}
	}
	text := ""
	if m, ok := firstTruthy(detail, "message", "detail"); ok {
		if s, isStr := strOf(m); isStr {
			text = truncRunes(s, textLimit)
		}
	}
	code := ""
	if c, ok := firstTruthy(detail, "code", "type"); ok {
		if s, isStr := strOf(c); isStr {
			code = strings.ToLower(s)
		}
	}
	if mraw, ok := detail.Get("metadata"); ok {
		if md, isObj := objOf(mraw); isObj {
			if rraw, has := md.Get("raw"); has {
				if s, isStr := strOf(rraw); isStr {
					if nested, found := parseText(status, truncRunes(s, textLimit)); found {
						return nested, true
					}
				}
			}
		}
	}
	context := find(patContext, text)
	input := find(patInput1, text)
	if !input.Set {
		input = find(patInput2, text)
	}
	if st, ok := search(patTooLong, text); ok {
		input, context = Num{V: atoi(st.capture(0)), Set: true}, Num{V: atoi(st.capture(1)), Set: true}
	}
	if st, ok := search(patSum, text); ok {
		input, context = Num{V: atoi(st.capture(0)), Set: true}, Num{V: atoi(st.capture(2)), Set: true}
	}
	output := find(patOutput1, text)
	if !output.Set {
		output = find(patOutput2, text)
	}
	// NVIDIA: {"details": {"type": "context_length", "limit": N, "actual": M}} at the top level or under "error".
	var details *jsonedit.Obj
	var detailsRaw json.RawMessage
	if r, ok := errObj.Get("details"); ok && !isNull(r) {
		detailsRaw = r
	} else if r, ok := errObj.Get("error"); ok {
		if nested, isObj := objOf(r); isObj {
			if dr, has := nested.Get("details"); has && !isNull(dr) {
				detailsRaw = dr
			}
		}
	}
	if detailsRaw != nil {
		if d, isObj := objOf(detailsRaw); isObj {
			details = d
		}
	}
	if details != nil {
		if t, ok := details.Get("type"); ok {
			if s, isStr := strOf(t); isStr && s == "context_length" {
				context = context.or(posMember(details, "limit"))
				input = input.or(posMember(details, "actual"))
				// the reference's early definite = True is overwritten below; it is not reproduced as state
			}
		}
	}
	definite := context.Set || output.Set ||
		code == "context_length_exceeded" || code == "max_tokens_exceeded" || code == "prompt_too_long" ||
		reDefinite.MatchString(text)
	if !definite {
		return Evidence{}, false
	}
	context = context.or(posMember(detail, "max_context_length")).or(posMember(detail, "context_length"))
	input = input.or(posMember(detail, "input_tokens")).or(posMember(detail, "prompt_tokens"))
	output = output.or(posMember(detail, "max_output_tokens"))
	return Evidence{ContextWindow: context, InputTokens: input, MaxOutputTokens: output}, true
}

// validationCaps collects the ctx.le caps of FastAPI "less_than_equal" items located at body.max_tokens-like fields.
func validationCaps(items []json.RawMessage) []int64 {
	var caps []int64
	for _, ir := range items {
		item, isObj := objOf(ir)
		if !isObj {
			continue
		}
		if t, ok := item.Get("type"); !ok || !isStrEq(t, "less_than_equal") {
			continue
		}
		lr, ok := item.Get("loc")
		if !ok {
			continue
		}
		loc, isArr := arrayOf(lr)
		if !isArr || len(loc) == 0 {
			continue
		}
		good := isOutputField(loc[len(loc)-1])
		for _, part := range loc {
			if !good {
				break
			}
			good = isStrEq(part, "body") || isOutputField(part)
		}
		if !good {
			continue
		}
		cr, ok := item.Get("ctx")
		if !ok {
			continue
		}
		ctx, isCtx := objOf(cr)
		if !isCtx {
			continue
		}
		if le, ok := ctx.Get("le"); ok {
			if v, okv := model.PositiveInt(le); okv {
				caps = append(caps, v)
			}
		}
	}
	return caps
}

func isOutputField(raw json.RawMessage) bool {
	s, ok := strOf(raw)
	if !ok {
		return false
	}
	for _, f := range OutputFields {
		if s == f {
			return true
		}
	}
	return false
}

func isStrEq(raw json.RawMessage, want string) bool {
	s, ok := strOf(raw)
	return ok && s == want
}

func posMember(o *jsonedit.Obj, key string) Num {
	raw, ok := o.Get(key)
	if !ok {
		return Num{}
	}
	return pos(model.PositiveInt(raw))
}

// Actions of a recovery plan, exactly the strings of the reference (also the X-Context-Recovery header values).
const (
	ActionNotContextError         = "not_context_error"
	ActionRetryExhausted          = "retry_exhausted"
	ActionCompactInput            = "compact_input"
	ActionSetExplicitOutputLimit  = "set_explicit_output_limit"
	ActionCompactInputOrReduceOut = "compact_input_or_reduce_output"
	ActionAdjustReasoningBudget   = "adjust_reasoning_budget"
	ActionReducedOutput           = "reduced_output"
)

// Header names and hint texts of the recovery diagnostics.
const (
	HeaderRecovery     = "X-Context-Recovery"
	HeaderHint         = "X-Context-Recovery-Hint"
	HeaderOutputTokens = "X-Context-Output-Tokens"
	HintReduced        = "Output ceiling reduced; input preserved."
	HintCompact        = "Compact input or lower output/thinking budget; original input was preserved."
)

// Plan is ContextRecoveryPlan. Evidence is nil exactly for ActionNotContextError; RetryPayload is non-nil exactly for
// ActionReducedOutput.
type Plan struct {
	Evidence     *Evidence
	RetryPayload *jsonedit.Obj
	Action       string
}

// Hint is the X-Context-Recovery-Hint value for the plan.
func (p Plan) Hint() string {
	if p.RetryPayload != nil {
		return HintReduced
	}
	return HintCompact
}

// PlanRecovery is plan_context_recovery: it never mutates payload; a reduced retry is a copy that differs from it only
// in the single output-limit field.
func PlanRecovery(payload *jsonedit.Obj, status int, errBody []byte, attempted bool) Plan {
	ev, ok := ParseContextError(status, errBody)
	if !ok {
		return Plan{Action: ActionNotContextError}
	}
	return planFromEvidence(payload, ev, attempted)
}

func planFromEvidence(payload *jsonedit.Obj, ev Evidence, attempted bool) Plan {
	evp := &ev
	if attempted {
		return Plan{Evidence: evp, Action: ActionRetryExhausted}
	}
	if payload == nil {
		payload = jsonedit.NewObj()
	}
	room := Num{}
	if ev.ContextWindow.Truthy() && ev.InputTokens.Set {
		r := ev.ContextWindow.V - ev.InputTokens.V
		if r <= 0 {
			return Plan{Evidence: evp, Action: ActionCompactInput}
		}
		room = Num{V: r, Set: true}
	}
	var fields []string
	for _, k := range OutputFields {
		if payload.Has(k) {
			fields = append(fields, k)
		}
	}
	if len(fields) != 1 {
		return Plan{Evidence: evp, Action: ActionSetExplicitOutputLimit}
	}
	field := fields[0]
	raw, _ := payload.Get(field)
	current, okInt := intLiteral(raw)
	if !okInt || current <= 0 {
		return Plan{Evidence: evp, Action: ActionSetExplicitOutputLimit}
	}
	var cap int64
	have := false
	for _, c := range []Num{room, ev.MaxOutputTokens} {
		if c.Set && c.V > 0 && (!have || c.V < cap) {
			cap, have = c.V, true
		}
	}
	if !have {
		return Plan{Evidence: evp, Action: ActionCompactInputOrReduceOut}
	}
	if cap >= current {
		return Plan{Evidence: evp, Action: ActionCompactInputOrReduceOut}
	}
	if reasoningFloor(payload) >= cap {
		return Plan{Evidence: evp, Action: ActionAdjustReasoningBudget}
	}
	retry := payload.Clone()
	_ = retry.Set(field, cap)
	return Plan{Evidence: evp, RetryPayload: retry, Action: ActionReducedOutput}
}

// reasoningFloor is the largest explicit minimum-output or reasoning allocation in the payload; the repair never
// lowers the output limit beneath it.
func reasoningFloor(payload *jsonedit.Obj) int64 {
	var minimum int64
	bump := func(o *jsonedit.Obj, keys ...string) {
		for _, k := range keys {
			if v := posMember(o, k); v.Set && v.V > minimum {
				minimum = v.V
			}
		}
	}
	bump(payload, "min_tokens", "min_new_tokens", "reasoning_budget", "max_thinking_tokens")
	for _, name := range []string{"thinking", "reasoning"} {
		if raw, ok := payload.Get(name); ok {
			if d, isObj := objOf(raw); isObj {
				bump(d, "budget_tokens", "max_tokens")
			}
		}
	}
	if raw, ok := payload.Get("chat_template_kwargs"); ok {
		if d, isObj := objOf(raw); isObj {
			bump(d, "reasoning_budget", "max_thinking_tokens", "thinking_budget")
		}
	}
	return minimum
}

// State is ContextRecoveryState plus the loop memory of context_request: whether recovery is enabled for the surface,
// whether the single repair was spent, the diagnostic headers, and the reduced ceiling that must survive key rotation.
// It belongs to one request and is not safe for concurrent use.
type State struct {
	Enabled      bool
	Attempted    bool
	headers      map[string]string
	outputField  string
	outputTokens int64
	hasCeiling   bool
}

// NewState returns a State; enabled=false makes Prepare and Observe no-ops.
func NewState(enabled bool) *State {
	return &State{Enabled: enabled, headers: map[string]string{}}
}

// Headers is the set of X-Context-* diagnostics collected so far (a copy).
func (s *State) Headers() map[string]string {
	out := make(map[string]string, len(s.headers))
	for k, v := range s.headers {
		out[k] = v
	}
	return out
}

// Prepare is the head of context_request._run: after a repair, a later attempt (a rotated key after a quota or auth
// failure) keeps the reduced ceiling, never raising it back, while every other field stays as the client sent it.
// The returned object is payload itself unless the ceiling had to be applied, in which case it is a copy.
func (s *State) Prepare(payload *jsonedit.Obj) *jsonedit.Obj {
	if !s.Enabled || payload == nil || !s.hasCeiling {
		return payload
	}
	raw, ok := payload.Get(s.outputField)
	if !ok {
		return payload
	}
	if cur, isInt := intLiteral(raw); isInt && cur > s.outputTokens {
		cp := payload.Clone()
		_ = cp.Set(s.outputField, s.outputTokens)
		return cp
	}
	return payload
}

// Observe is the body of context_request._run for one upstream response: status and body are those of the attempt
// that was just made with payload. It returns the payload for the single allowed retry (nil when the response must be
// returned to the client as is) and the plan, whose Evidence (when non-nil) the caller records in the model store.
// Observe updates the diagnostic headers and spends the one repair.
func (s *State) Observe(payload *jsonedit.Obj, status int, body []byte) (retry *jsonedit.Obj, plan Plan) {
	if !s.Enabled || payload == nil || !gateStatus(status) {
		return nil, Plan{Action: ActionNotContextError}
	}
	plan = PlanRecovery(payload, status, body, s.Attempted)
	if plan.Evidence == nil {
		return nil, plan
	}
	s.headers[HeaderRecovery] = plan.Action
	s.headers[HeaderHint] = plan.Hint()
	if plan.RetryPayload == nil {
		return nil, plan
	}
	s.Attempted = true
	for _, k := range OutputFields {
		if plan.RetryPayload.Has(k) {
			raw, _ := plan.RetryPayload.Get(k)
			v, _ := intLiteral(raw)
			s.outputField, s.outputTokens, s.hasCeiling = k, v, true
			s.headers[HeaderOutputTokens] = strconv.FormatInt(v, 10)
			break
		}
	}
	return plan.RetryPayload, plan
}
