package helps

import (
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
)

const codexPrefixPromptCacheNamespace = "cli-proxy-api:codex:prefix-prompt-cache\x00"

// CodexPrefixPromptCacheKey derives a routing hint from the leading instruction text.
func CodexPrefixPromptCacheKey(payload []byte) string {
	messages := ojson.GetBytesNoCopy(payload, "messages")
	if !messages.IsArray() {
		return ""
	}

	var instructions strings.Builder
	appendText := func(text string) {
		if text == "" {
			return
		}
		if instructions.Len() > 0 {
			instructions.WriteByte('\n')
		}
		instructions.WriteString(text)
	}
	messages.ForEach(func(_, message ojson.Result) bool {
		switch message.Get("role").String() {
		case "system", "developer":
			content := message.Get("content")
			switch {
			case content.Type == ojson.String:
				appendText(content.Str)
			case content.IsArray():
				content.ForEach(func(_, part ojson.Result) bool {
					if text := part.Get("text"); part.Get("type").String() == "text" && text.Type == ojson.String {
						appendText(text.Str)
					}
					return true
				})
			}
			return true
		default:
			return false
		}
	})
	prefix := instructions.String()
	if strings.TrimSpace(prefix) == "" {
		return ""
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(codexPrefixPromptCacheNamespace+prefix)).String()
}
