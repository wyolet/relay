package v1

import (
	"fmt"
	"iter"
	"regexp"
	"slices"
	"strings"
)

// AsyncToolsPlaceholder in the system prompt is replaced by a paragraph that explains slow tool calls to the model, worded for the form its outputs get (AsyncTools). Nothing explains them without it, and using it is recommended. The system prompt is Request.Instructions, the system and developer messages before any other message, call or output, and the hoisted ones; anywhere else the text is sent as it is.
//
// Every other "{{relay.…}}" in the system prompt is refused by Request.Validate.
const AsyncToolsPlaceholder = "{{relay.async_tools}}"

// relayPlaceholder matches every name in the namespace of AsyncToolsPlaceholder, also one with spaces, which is a misspelling.
var relayPlaceholder = regexp.MustCompile(`\{\{\s*relay\s*\.[^{}]*\}\}`)

// ReplaceAsyncToolsPlaceholder returns r with text in the place of every AsyncToolsPlaceholder in the system prompt. r is never modified, and is returned itself when there is none.
func (r *Request) ReplaceAsyncToolsPlaceholder(text string) *Request {
	if !r.hasAsyncToolsPlaceholder() {
		return r
	}
	changed := *r
	changed.Instructions = strings.ReplaceAll(r.Instructions, AsyncToolsPlaceholder, text)
	changed.Input = slices.Clone(r.Input)
	for i, m := range systemPromptMessages(r.Input) {
		message := *m
		message.Content = slices.Clone(m.Content)
		for j, p := range message.Content {
			switch p := p.(type) {
			case *TextPart:
				message.Content[j] = &TextPart{Text: strings.ReplaceAll(p.Text, AsyncToolsPlaceholder, text)}
			case *OutputTextPart:
				message.Content[j] = &OutputTextPart{Text: strings.ReplaceAll(p.Text, AsyncToolsPlaceholder, text), Annotations: p.Annotations}
			}
		}
		changed.Input[i] = &message
	}
	return &changed
}

func (r *Request) hasAsyncToolsPlaceholder() bool {
	if strings.Contains(r.Instructions, AsyncToolsPlaceholder) {
		return true
	}
	for _, m := range systemPromptMessages(r.Input) {
		for _, p := range m.Content {
			if strings.Contains(partText(p), AsyncToolsPlaceholder) {
				return true
			}
		}
	}
	return false
}

// checkPlaceholders returns an error that quotes the first name in relay's namespace of the system prompt that is not AsyncToolsPlaceholder.
func (r *Request) checkPlaceholders() error {
	if err := checkPlaceholderNames(r.Instructions); err != nil {
		return fmt.Errorf("instructions: %w", err)
	}
	for i, m := range systemPromptMessages(r.Input) {
		for _, p := range m.Content {
			if err := checkPlaceholderNames(partText(p)); err != nil {
				return fmt.Errorf("input[%d].content: %w", i, err)
			}
		}
	}
	return nil
}

func checkPlaceholderNames(text string) error {
	for _, name := range relayPlaceholder.FindAllString(text, -1) {
		if name != AsyncToolsPlaceholder {
			return fmt.Errorf("%q is not a placeholder, the only one is %q", name, AsyncToolsPlaceholder)
		}
	}
	return nil
}

// systemPromptMessages yields the messages of items that belong to the system prompt, wherever a wire shape puts them: the leading system messages and the hoisted ones. Reasoning does not start the conversation, as in systemAsUser.
func systemPromptMessages(items []Item) iter.Seq2[int, *Message] {
	return func(yield func(int, *Message) bool) {
		started := false
		for i, it := range items {
			m, ok := systemMessage(it)
			if !ok {
				started = started || it.ItemType() != ItemTypeReasoning
				continue
			}
			if (!started || m.Hoist) && !yield(i, m) {
				return
			}
		}
	}
}
