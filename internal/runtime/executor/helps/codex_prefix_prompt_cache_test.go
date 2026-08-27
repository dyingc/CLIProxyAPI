package helps

import "testing"

func TestCodexPrefixPromptCacheKeyIgnoresUserMessage(t *testing.T) {
	first := CodexPrefixPromptCacheKey([]byte(`{"messages":[
		{"role":"system","content":"shared rules"},
		{"role":"user","content":"chunk one"}]}`))
	second := CodexPrefixPromptCacheKey([]byte(`{"messages":[
		{"role":"system","content":"shared rules"},
		{"role":"user","content":"a completely different chunk"}]}`))

	if first == "" {
		t.Fatal("expected a key for a payload with a system message")
	}
	if first != second {
		t.Fatalf("key changed with the user message: %q vs %q", first, second)
	}
}

func TestCodexPrefixPromptCacheKeySeparatesInstructions(t *testing.T) {
	translator := CodexPrefixPromptCacheKey([]byte(`{"messages":[
		{"role":"system","content":"you translate"},
		{"role":"user","content":"same body"}]}`))
	summarizer := CodexPrefixPromptCacheKey([]byte(`{"messages":[
		{"role":"system","content":"you summarize"},
		{"role":"user","content":"same body"}]}`))

	if translator == summarizer {
		t.Fatal("different system prompts must not share a key")
	}
}

func TestCodexPrefixPromptCacheKeyStopsAtFirstNonInstruction(t *testing.T) {
	// A trailing developer message sits behind user content, so it belongs to the
	// per-request tail rather than the shared prefix.
	leading := CodexPrefixPromptCacheKey([]byte(`{"messages":[
		{"role":"system","content":"rules"},
		{"role":"user","content":"body"},
		{"role":"developer","content":"per-request note"}]}`))
	bare := CodexPrefixPromptCacheKey([]byte(`{"messages":[
		{"role":"system","content":"rules"},
		{"role":"user","content":"body"}]}`))

	if leading != bare {
		t.Fatal("content after the first user message must not affect the key")
	}
}

func TestCodexPrefixPromptCacheKeyReadsStructuredContent(t *testing.T) {
	structured := CodexPrefixPromptCacheKey([]byte(`{"messages":[
		{"role":"system","content":[{"type":"text","text":"rule a"},{"type":"text","text":"rule b"}]},
		{"role":"user","content":"body"}]}`))
	plain := CodexPrefixPromptCacheKey([]byte(`{"messages":[
		{"role":"system","content":"rule a\nrule b"},
		{"role":"user","content":"body"}]}`))

	if structured != plain {
		t.Fatalf("structured and plain content must agree: %q vs %q", structured, plain)
	}
}

func TestCodexPrefixPromptCacheKeyEmptyWithoutInstructions(t *testing.T) {
	for name, payload := range map[string]string{
		"no system message": `{"messages":[{"role":"user","content":"body"}]}`,
		"blank system":      `{"messages":[{"role":"system","content":"   "},{"role":"user","content":"body"}]}`,
		"no messages":       `{"model":"gpt-5.5"}`,
		"empty payload":     ``,
	} {
		if got := CodexPrefixPromptCacheKey([]byte(payload)); got != "" {
			t.Errorf("%s: expected empty key, got %q", name, got)
		}
	}
}
