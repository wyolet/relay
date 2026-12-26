// Package msgtext compares the text of messages decoded from JSON, for the wire shapes that take it as a string or as text blocks. It does not read messages itself.
package msgtext

import "slices"

// Single returns the text of content when it is a list of one block that holds nothing but text, its type one of textTypes, and content itself otherwise.
func Single(content any, textTypes ...string) any {
	blocks, _ := content.([]any)
	if len(blocks) != 1 {
		return content
	}
	block, _ := blocks[0].(map[string]any)
	kind, _ := block["type"].(string)
	text, isText := block["text"].(string)
	if len(block) != 2 || !isText || !slices.Contains(textTypes, kind) {
		return content
	}
	return text
}
