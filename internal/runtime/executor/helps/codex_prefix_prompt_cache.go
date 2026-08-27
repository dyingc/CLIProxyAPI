package helps

import (
	"strings"

	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

const codexPrefixPromptCacheNamespace = "cli-proxy-api:codex:prefix-prompt-cache\x00"

// CodexPrefixPromptCacheKey derives a prompt_cache_key from the leading
// system/developer messages of an OpenAI chat completions payload.
//
// The default session identity hashes the first user message, which is stable
// across the turns of a conversation but distinct for every call of a batch
// workload that shares one system prompt. Keying on the instruction prefix
// instead keeps such a workload on a single upstream cache while still
// separating callers that use different system prompts.
//
// It returns an empty string when the payload carries no leading instructions,
// leaving the caller's existing fallbacks in charge.
func CodexPrefixPromptCacheKey(payload []byte) string {
	if len(payload) == 0 {
		return ""
	}
	messages := gjson.GetBytes(payload, "messages")
	if !messages.IsArray() {
		return ""
	}

	var builder strings.Builder
	messages.ForEach(func(_, message gjson.Result) bool {
		switch strings.ToLower(strings.TrimSpace(message.Get("role").String())) {
		case "system", "developer":
			appendCodexInstructionText(&builder, message.Get("content"))
			return true
		default:
			// Only the leading instruction block is shared across a batch; stop
			// at the first message that carries per-request content.
			return false
		}
	})

	instructions := builder.String()
	if strings.TrimSpace(instructions) == "" {
		return ""
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(codexPrefixPromptCacheNamespace+instructions)).String()
}

// appendCodexInstructionText flattens a message content value into builder.
// Content is either a plain string or an array of typed parts; non-text parts
// carry no stable prefix meaning and are skipped.
func appendCodexInstructionText(builder *strings.Builder, content gjson.Result) {
	write := func(text string) {
		if text == "" {
			return
		}
		if builder.Len() > 0 {
			builder.WriteByte('\n')
		}
		builder.WriteString(text)
	}

	switch {
	case content.Type == gjson.String:
		write(content.String())
	case content.IsArray():
		content.ForEach(func(_, part gjson.Result) bool {
			if text := part.Get("text"); text.Type == gjson.String {
				write(text.String())
			}
			return true
		})
	}
}
