package client

import "uuid"

// NewSessionID returns a random unique id for v1.SessionConfig.ID. The client never calls it: a request goes out with the session its caller set, or with none.
func NewSessionID() string { return uuid.New().String() }
