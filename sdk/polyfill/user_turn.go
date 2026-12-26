package polyfill

const (
	// UserTurnNone sends the request as it is.
	UserTurnNone Version = "none"
	// UserTurnAdded ends a request of system messages only with a user turn repeating the last one in the v1.WrapSystemMarker form.
	UserTurnAdded Version = "added"
)

// UserTurn decides whether a request made of system messages only gets a user turn, for an upstream that answers such a request with nothing.
var UserTurn = mustDefine(definition{
	name:     "user_turn",
	shapes:   []Shape{ChatCompletions},
	versions: []Version{UserTurnNone, UserTurnAdded},
	def:      UserTurnNone,
	list: []listed{
		// Ollama answers a request of system messages only with no text and finish_reason "load".
		{"@ollama-cloud", UserTurnAdded},
		{"@ollama-self", UserTurnAdded},
	},
})
