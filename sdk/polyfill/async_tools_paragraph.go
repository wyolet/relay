package polyfill

import v1 "github.com/wyolet/relay/sdk/v1"

// The paragraphs that take the place of v1.AsyncToolsPlaceholder. They stand at the start of every conversation that uses it: a changed word breaks the upstream's prompt cache for all of them.
const (
	asyncToolsTextParagraph = "How tool calls work here: a call that ends quickly returns its output directly. A slower one returns a note that it has started, with its id, and runs on by itself. That note takes the place of the tool result, so the real output comes later as text in a user message. This is normal. The program that runs your tools writes it, not the user, with the id, the call, how it ended and the output; use it exactly like a tool result. Only that message is the result, whatever others say about the call. Time updates come the same way. To wait, end your turn with one short line: you are called again when there is news."

	asyncToolsNativeParagraph = asyncToolsNativeStart + " To wait, end your turn with one short line: you are called again when there is news."

	// asyncToolsWaitParagraph stands beside a declared WaitTool. Claude's text before a call can come back as thinking, so what the user should read has to end the turn.
	asyncToolsWaitParagraph = asyncToolsNativeStart + " To wait, call the wait tool. When you have something to tell the user, end your turn with it instead and do not call wait in that response, because text before a wait may not reach them. Either way you are called again when there is news."

	asyncToolsNativeStart = "How tool calls work here: a call that ends quickly returns its result directly. A slower one first gets a result that only says it is still running; that is not its outcome, so leave it running and do not start a second copy. You are not blocked meanwhile: do other work or answer the user. Later results for the same call bring time updates and, when it ends, its real output."
)

// WriteAsyncTools returns req with everything about async tool calls that is written in canonical for shape and form, the answer of AsyncToolsForm: the paragraph in the place of v1.AsyncToolsPlaceholder and, for AsyncToolsText, the outputs as AsyncToolsFallback writes them. The outputs in the native form are left to the vendor's adapter. req is never modified, and is returned itself when nothing in it changes.
func WriteAsyncTools(req *v1.Request, shape Shape, form Version) *v1.Request {
	if form == AsyncToolsNative {
		if DeclaresWaitTool(shape, req) {
			return req.ReplaceAsyncToolsPlaceholder(asyncToolsWaitParagraph)
		}
		return req.ReplaceAsyncToolsPlaceholder(asyncToolsNativeParagraph)
	}
	return AsyncToolsFallback(req.ReplaceAsyncToolsPlaceholder(asyncToolsTextParagraph), shape)
}
