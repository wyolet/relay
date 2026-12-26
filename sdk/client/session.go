package client

import "uuid"

// NewSessionID returns a random unique id for v1.SessionConfig.ID. Call it once per session, store the id and send it with every request of the session: an id used again continues the old session. The client never calls it: a request goes out with the session its caller set, or with none.
func NewSessionID() string { return uuid.New().String() }
