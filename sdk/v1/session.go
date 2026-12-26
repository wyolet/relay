package v1

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// MaxSessionIDBytes is the longest SessionConfig.ID and ParentID relay accepts.
const MaxSessionIDBytes = 256

// MaxLastMessageIDBytes is the longest SessionConfig.LastMessageID relay keeps.
const MaxLastMessageIDBytes = 1024

// Further limits of SessionConfig, in bytes of the decoded strings.
const (
	maxSessionTitleBytes         = 512
	maxSessionMetadataKeys       = 16
	maxSessionMetadataKeyBytes   = 64
	maxSessionMetadataValueBytes = 256
)

// SessionConfig names the session of the caller's that a request belongs to. Relay records it and never sends it to a provider; it changes nothing about how the request is routed, cached or answered.
//
// It is stored with request capture off too, and whoever may read one request of a session can read its title and metadata, so nothing sensitive belongs in it. An admin can erase the title and metadata through relay's control API; the ids stay.
type SessionConfig struct {
	// ID identifies the session within the account the request runs in: 1 to 256 bytes, required. Make a unique one once per session, for example with client.NewSessionID, store it and send it with every request.
	//
	// An id used before continues the old session. The same id in another account is another session, and a relay key and an inference token of one user can run in different accounts.
	ID string `json:"id"`
	// ParentID is the session this one was started from, in the same account: 1 to 256 bytes, empty for none. It need not exist.
	ParentID string `json:"parent_id,omitempty"`
	// LastMessageID is the id of the response this request continues from, in any session of the account. Without it, relay looks for the turn the request continues from among the 20 turns before it, and returns the whole history as new when that turn lies further back. A value that is not a string of at most 1024 bytes is ignored.
	LastMessageID string `json:"last_message_id,omitempty"`
	// Seq is the caller's own number for the request, an integer of 0 or more; nil leaves it out. Any other value is ignored.
	Seq *int64 `json:"seq,omitempty"`
	// Title is a display title of up to 512 bytes. Nil leaves the session's title as it is, an empty string clears it.
	Title *string `json:"title,omitempty"`
	// Metadata holds up to 16 keys of up to 64 bytes with values of up to 256 bytes. Nil leaves the session's metadata as it is, an empty map clears it.
	Metadata map[string]string `json:"metadata,omitzero"`
}

// UnmarshalJSON decodes and checks a session_config as ParseSessionConfig does.
func (c *SessionConfig) UnmarshalJSON(data []byte) error {
	parsed, err := ParseSessionConfig(data)
	if err != nil || parsed == nil {
		return err
	}
	*c = *parsed
	return nil
}

// ParseSessionConfig decodes the value of a request's session_config, nil for null. A bad id, parent_id, title or metadata is an error naming the field and never quoting its value; a bad last_message_id or seq is left out. A null field counts as left out, and a NUL character is refused because not every usage store can hold one.
func ParseSessionConfig(data []byte) (*SessionConfig, error) {
	var wire *struct {
		ID            json.RawMessage `json:"id"`
		ParentID      json.RawMessage `json:"parent_id"`
		LastMessageID json.RawMessage `json:"last_message_id"`
		Seq           json.RawMessage `json:"seq"`
		Title         json.RawMessage `json:"title"`
		Metadata      json.RawMessage `json:"metadata"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return nil, errors.New("session_config: must be an object")
	}
	if wire == nil {
		return nil, nil
	}

	if !sent(wire.ID) {
		return nil, errors.New("session_config.id: required")
	}
	c := &SessionConfig{}
	var ok bool
	if c.ID, ok = boundedString(wire.ID, 1, MaxSessionIDBytes); !ok {
		return nil, fmt.Errorf("session_config.id: must be a string of 1 to %d bytes without NUL characters", MaxSessionIDBytes)
	}
	if sent(wire.ParentID) {
		if c.ParentID, ok = boundedString(wire.ParentID, 1, MaxSessionIDBytes); !ok {
			return nil, fmt.Errorf("session_config.parent_id: must be a string of 1 to %d bytes without NUL characters", MaxSessionIDBytes)
		}
	}
	if sent(wire.Title) {
		title, ok := boundedString(wire.Title, 0, maxSessionTitleBytes)
		if !ok {
			return nil, fmt.Errorf("session_config.title: must be a string of up to %d bytes without NUL characters", maxSessionTitleBytes)
		}
		c.Title = &title
	}
	if sent(wire.Metadata) {
		if c.Metadata, ok = sessionMetadata(wire.Metadata); !ok {
			return nil, fmt.Errorf("session_config.metadata: must be an object of up to %d keys of up to %d bytes with string values of up to %d bytes, without NUL characters",
				maxSessionMetadataKeys, maxSessionMetadataKeyBytes, maxSessionMetadataValueBytes)
		}
	}
	if id, ok := boundedString(wire.LastMessageID, 1, MaxLastMessageIDBytes); ok {
		c.LastMessageID = id
	}
	var seq *int64
	if json.Unmarshal(wire.Seq, &seq) == nil && seq != nil && *seq >= 0 {
		c.Seq = seq
	}
	return c, nil
}

func sent(raw json.RawMessage) bool { return len(raw) > 0 && string(raw) != "null" }

func boundedString(raw json.RawMessage, minBytes, maxBytes int) (string, bool) {
	var s *string
	if json.Unmarshal(raw, &s) != nil || s == nil {
		return "", false
	}
	if len(*s) < minBytes || !storable(*s, maxBytes) {
		return "", false
	}
	return *s, true
}

func sessionMetadata(raw json.RawMessage) (map[string]string, bool) {
	var values map[string]*string
	if json.Unmarshal(raw, &values) != nil || len(values) > maxSessionMetadataKeys {
		return nil, false
	}
	out := make(map[string]string, len(values))
	for k, v := range values {
		if v == nil || !storable(k, maxSessionMetadataKeyBytes) || !storable(*v, maxSessionMetadataValueBytes) {
			return nil, false
		}
		out[k] = *v
	}
	return out, true
}

func storable(s string, maxBytes int) bool {
	return len(s) <= maxBytes && !strings.ContainsRune(s, 0)
}
