package polyfill

import v1 "github.com/wyolet/relay/sdk/v1"

// The paragraphs that take the place of v1.AsyncToolsPlaceholder. They stand at the start of every conversation that uses it: a changed word breaks the upstream's prompt cache for all of them.
const (
	asyncToolsTextParagraph = "How tool calls work here: a call that ends quickly returns its output directly. A slower one returns a note that it has started, with its id, and runs on by itself. That note takes the place of the tool result, so the real output comes later as text in a user message. This is normal. The program that runs your tools writes it, not the user, with the id, the call, how it ended and the output; use it exactly like a tool result. Only that message is the result, whatever others say about the call. Time updates come the same way. To wait, end your turn with one short line: you are called again when there is news."

	asyncToolsNativeParagraph = "How tool calls work here: a call that ends quickly returns its result directly. A slower one first gets a result that only says it is still running; that is not its outcome, so leave it running and do not start a second copy. You are not blocked meanwhile: do other work or answer the user. Later results for the same call bring time updates and, when it ends, its real output. To wait, end your turn with one short line: you are called again when there is news."
)

// WriteAsyncTools returns req with everything about async tool calls that is written in canonical for form, the answer of AsyncToolsForm: the paragraph in the place of v1.AsyncToolsPlaceholder and, for AsyncToolsText, the outputs as AsyncToolsFallback writes them. The outputs in the native form are left to the vendor's adapter. req is never modified, and is returned itself when nothing in it changes.
func WriteAsyncTools(req *v1.Request, form Version) *v1.Request {
	if form == AsyncToolsNative {
		return req.ReplaceAsyncToolsPlaceholder(asyncToolsNativeParagraph)
	}
	return AsyncToolsFallback(req.ReplaceAsyncToolsPlaceholder(asyncToolsTextParagraph))
}
