package usage

import "strings"

// ValidGroupBy lists the accepted static GroupBy values. Used by the HTTP
// endpoint to reject typos with a clear 400 instead of silently
// grouping on nothing. "tags.<key>" and "extras.<key>" are additionally
// accepted as dynamic dimensions — see MapGroupKey.
var ValidGroupBy = []string{
	"relay_key_hash",
	"policy_id",
	"pool_id",
	"account_id",
	"lane_account_id",
	"via_account_id",
	"model_id",
	"host_id",
	"host_key_id",
	"source",
	"finish_reason",
	"error_kind",
	"refusal",
	"model",
	"host",
	"policy",
	"provider",
	"project_id",
	"team_id",
	"principal_id",
	"credential_id",
	"project",
	"team",
	"principal",
	"relay_key",
	"session_id",
}

// MaxTagKeyLen caps a single tag key. Enforced at write time
// (app/usagelog tag validation) and reused by MapGroupKey so an
// unwritable key can't become a group dimension.
const MaxTagKeyLen = 64

// MapGroupKey splits a dynamic map group dimension — "tags.<key>" (caller
// tags) or "extras.<key>" (relay-stamped provenance: instance, client_ip,
// resolved_via) — into the Event map column and the key within it. ok is
// false when g isn't map-shaped or the key is empty / over MaxTagKeyLen.
// Backends MUST bind the returned key as a query parameter, never splice
// it into SQL text; column is one of the two fixed names and safe to embed.
func MapGroupKey(g string) (column, key string, ok bool) {
	for _, column = range []string{"tags", "extras"} {
		key, found := strings.CutPrefix(g, column+".")
		if !found {
			continue
		}
		if key == "" || len(key) > MaxTagKeyLen {
			return "", "", false
		}
		return column, key, true
	}
	return "", "", false
}

// GroupByNone aggregates the whole filtered slice into one row whose Group is an empty map. It is not a dimension, so ValidGroupBy leaves it out.
const GroupByNone = "none"

// IsValidGroupBy reports whether g is GroupByNone or one of the supported group dimensions (a ValidGroupBy entry or a dynamic map one).
func IsValidGroupBy(g string) bool {
	if g == GroupByNone {
		return true
	}
	for _, v := range ValidGroupBy {
		if g == v {
			return true
		}
	}
	_, _, ok := MapGroupKey(g)
	return ok
}

// Grouped reports whether groupBy splits rows by a dimension; "" (one ungrouped series) and GroupByNone do not.
func Grouped(groupBy string) bool {
	return groupBy != "" && groupBy != GroupByNone
}

// GroupKey tells the groups of one dimension apart. Account is set only when BySession: a session id is unique within its account and no further.
type GroupKey struct{ Value, Account string }

const sessionDim = "session_id"

// BySession reports whether dim takes a session as its value: the pair of lane_account_id and session_id, which an event lacking either does not have.
func BySession(dim string) bool { return dim == sessionDim }

// groupOf is the group of ev, with ok false when ev is in none of the dimension's groups.
func groupOf(ev Event, groupBy string) (key GroupKey, ok bool) {
	if BySession(groupBy) {
		return GroupKey{Value: ev.SessionID, Account: ev.LaneAccountID}, ev.SessionID != "" && ev.LaneAccountID != ""
	}
	return GroupKey{Value: groupKey(ev, groupBy)}, true
}

// GroupLabel is a row's Group map: nil for "", {} for GroupByNone, the account and the session id when BySession, {groupBy: value} otherwise. Every backend builds labels through it so the shape cannot drift.
func GroupLabel(groupBy string, key GroupKey) map[string]string {
	switch groupBy {
	case "":
		return nil
	case GroupByNone:
		return map[string]string{}
	case sessionDim:
		return map[string]string{"lane_account_id": key.Account, sessionDim: key.Value}
	}
	return map[string]string{groupBy: key.Value}
}

// groupKey is ev's value in the groupBy column alone; groupOf adds the account a session id belongs to.
func groupKey(ev Event, groupBy string) string {
	if !Grouped(groupBy) {
		return ""
	}
	if column, key, ok := MapGroupKey(groupBy); ok {
		if column == "extras" {
			return ev.Extras[key]
		}
		return ev.Tags[key]
	}
	switch groupBy {
	case "relay_key_hash":
		return ev.RelayKeyHash
	case "policy_id":
		return ev.PolicyID
	case "pool_id":
		return ev.PoolID
	case "account_id":
		return ev.AccountID
	case "lane_account_id":
		return ev.LaneAccountID
	case "via_account_id":
		return ev.ViaAccountID
	case "project_id":
		return ev.ProjectID
	case "team_id":
		return ev.TeamID
	case "principal_id":
		return ev.PrincipalID
	case "credential_id":
		return ev.CredentialID
	case "model_id":
		return ev.ModelID
	case "host_id":
		return ev.HostID
	case "host_key_id":
		return ev.HostKeyID
	case "finish_reason":
		return ev.FinishReason
	case "error_kind":
		return ev.ErrorKind
	case "refusal":
		return ev.Refusal
	case "model":
		return ev.Model
	case "host":
		return ev.Host
	case "policy":
		return ev.Policy
	case "provider":
		return ev.Provider
	case "project":
		return ev.Project
	case "team":
		return ev.Team
	case "principal":
		return ev.Principal
	case "relay_key":
		return ev.RelayKey
	case "session_id":
		return ev.SessionID
	default: // "source"
		return ev.Source
	}
}
