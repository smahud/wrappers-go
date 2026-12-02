// Parity: common/translations/shared.py; common/translations/think_tags.py | TRANSLATIONS-007, TRANSLATIONS-008, TRANSLATIONS-009, TRANSLATIONS-010, TRANSLATIONS-011, TRANSLATIONS-012, TRANSLATIONS-013, TRANSLATIONS-026, TRANSLATIONS-027, TRANSLATIONS-028, TRANSLATIONS-029, TRANSLATIONS-041, TRANSLATIONS-045, TRANSLATIONS-049, STREAMING-054, RESPONSES-050, CONTRACT-026, CONTRACT-045, CONTRACT-053

// Package messages holds the shared Chat <-> Anthropic converters of the Python reference (common/translations):
// request and response conversion, inline think-tag handling and the streaming ThinkTagStreamFilter, DSML tool-markup
// parsing, the thinking-signature constant, orphan tool-message repair, role/max_tokens request guards,
// cache_control stripping and upstream-error normalisation.
//
// Everything here is a pure function over jsonedit values: no I/O, no goroutines, no struct decoding of payloads. Inputs
// are never mutated and results share no storage with them. Unknown fields are dropped only where the matrix says so
// (the Chat->Anthropic converter drops every field it does not map, TRANSLATIONS-010).
// NVIDIA-specific anthropic_compat conversions (Anthropic request -> Chat, streams) are not part of this package.
//
// Matrix row implemented by each exported function:
//
//	OpenAIChatToAnthropicRequest          TRANSLATIONS-007, -008, -009, -010, -011
//	AnthropicToOpenAIResponse(+JSON)      TRANSLATIONS-012
//	OpenAIToAnthropicResponse(+JSON)      TRANSLATIONS-013, -029
//	ParseDSMLFromText, FilterSpecialTokens TRANSLATIONS-026, CONTRACT-053
//	ExtractInlineThinking, StripTrailingThinkTags, ExtractInternalReasoning   TRANSLATIONS-027
//	ThinkTagStreamFilter                  TRANSLATIONS-028, STREAMING-054
//	ThinkingSignature, SignatureDeltaEvent TRANSLATIONS-029, STREAMING-054
//	RepairOrphanToolMessages(+Nous)       TRANSLATIONS-041, RESPONSES-050, CONTRACT-026
//	ValidateChatMessages, ValidateAnthropicMessages   CONTRACT-026
//	ValidateMaxTokens                     TRANSLATIONS-010
//	NormalizeUpstreamError(+Value)        TRANSLATIONS-045, CONTRACT-045
//	StripCacheControl(+Raw)               TRANSLATIONS-049
package messages
