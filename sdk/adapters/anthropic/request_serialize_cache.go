package anthropic

// anthropicMaxBreakpoints is Anthropic's per-request cap on cache_control blocks; one more is a 400.
const anthropicMaxBreakpoints = 4

// markHistoryBreakpoint puts a breakpoint on the last message, so the whole input is the cached prefix.
func markHistoryBreakpoint(msgs []anthropicCanonMsg, ttl string) {
	if len(msgs) > 0 {
		markLastBlock(&msgs[len(msgs)-1], ttl)
	}
}

// markPreviousInputBreakpoint puts a breakpoint where the previous request ended, right before the model's last reply. Anthropic looks back only 20 blocks from a breakpoint for an earlier cache write, so after a longer turn the one at the end of the input no longer finds it.
func markPreviousInputBreakpoint(msgs []anthropicCanonMsg, ttl string) {
	i := len(msgs) - 1
	for i >= 0 && msgs[i].Role != "assistant" {
		i--
	}
	for i--; i >= 0; i-- {
		if markLastBlock(&msgs[i], ttl) {
			return
		}
	}
}

// markLastBlock puts a breakpoint on the last block of m that can carry one, and reports whether there is any: Anthropic rejects cache_control on thinking and empty text blocks.
func markLastBlock(m *anthropicCanonMsg, ttl string) bool {
	switch c := m.Content.(type) {
	case string:
		m.Content = withCacheBreakpoint(c, ttl)
		return c != ""
	case []map[string]any:
		for i := len(c) - 1; i >= 0; i-- {
			switch c[i]["type"] {
			case "thinking", "redacted_thinking":
				continue
			case "text":
				if c[i]["text"] == "" {
					continue
				}
			}
			c[i]["cache_control"] = anthropicEphemeralCacheControl(ttl)
			return true
		}
	}
	return false
}

// trimMessageBreakpoints keeps message breakpoints within the cap left after the fixed ones (tools, system) and returns how many places stay free. The latest breakpoints stay: each covers a longer prefix than any before it, and the history breakpoint is always the last.
func trimMessageBreakpoints(msgs []anthropicCanonMsg, fixed int) int {
	var marked []map[string]any
	for _, m := range msgs {
		blocks, ok := m.Content.([]map[string]any)
		if !ok {
			continue
		}
		for _, b := range blocks {
			if _, ok := b["cache_control"]; ok {
				marked = append(marked, b)
			}
		}
	}
	excess := fixed + len(marked) - anthropicMaxBreakpoints
	for i := 0; i < excess && i < len(marked); i++ {
		// canonical: oldest ItemCacheConfig anchors dropped — Anthropic caps a request at 4 breakpoints, and a later anchor already covers the dropped one's prefix.
		delete(marked[i], "cache_control")
	}
	return max(0, -excess)
}
