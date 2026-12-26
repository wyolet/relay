package v1

import (
	"cmp"
	"fmt"
	"slices"
)

// RunningCall is a call whose latest output has StatusInProgress.
type RunningCall struct {
	CallID    string
	Name      string
	Arguments string // JSON string
	// LastReport is that latest output. It points into the history.
	LastReport *FunctionCallOutput
}

// RunningCalls returns the calls of history that are running, in the order they were made. A call without an output is not one of them; CheckHistory reports it. When two calls share an id, the later one replaces the earlier.
func RunningCalls(history []Item) []RunningCall {
	if !slices.ContainsFunc(history, reportsRunning) {
		return nil
	}
	var made []*RunningCall
	byID := map[string]*RunningCall{}
	for _, it := range history {
		switch v := it.(type) {
		case *FunctionCall:
			if earlier := byID[v.CallID]; earlier != nil {
				earlier.LastReport = nil
			}
			call := &RunningCall{CallID: v.CallID, Name: v.Name, Arguments: v.Arguments}
			byID[v.CallID] = call
			made = append(made, call)
		case *FunctionCallOutput:
			if call := byID[v.CallID]; call != nil {
				call.LastReport = v
			}
		}
	}
	var running []RunningCall
	for _, call := range made {
		if call.LastReport != nil && call.LastReport.Status == StatusInProgress {
			running = append(running, *call)
		}
	}
	return running
}

func reportsRunning(it Item) bool {
	out, ok := it.(*FunctionCallOutput)
	return ok && out.Status == StatusInProgress
}

// HistoryRule is a rule a history of calls and outputs must follow, named after the way it is broken.
type HistoryRule string

const (
	// CallWithoutOutput is a call that has no output among the items between the model's reply and its next one. A call that still runs needs one with StatusInProgress.
	CallWithoutOutput HistoryRule = "call_without_output"
	// OutputAfterFinal is an output for a call that already has one with a status other than StatusInProgress.
	OutputAfterFinal HistoryRule = "output_after_final"
	// OutputWithoutCall is an output for a call that does not stand before it in the history.
	OutputWithoutCall HistoryRule = "output_without_call"
)

// HistoryFinding is one place where a history breaks a rule. It is an error, so errors.As finds it in what Request.Validate and the client return.
type HistoryFinding struct {
	Rule   HistoryRule
	CallID string
	// Index is the position in the history of the call for CallWithoutOutput, and of the output for the other rules.
	Index int
}

func (f HistoryFinding) Error() string {
	switch f.Rule {
	case CallWithoutOutput:
		return fmt.Sprintf("input[%d]: the function_call with call_id %q has no output in the turn after it", f.Index, f.CallID)
	case OutputAfterFinal:
		return fmt.Sprintf("input[%d]: the function_call with call_id %q already has a final output", f.Index, f.CallID)
	case OutputWithoutCall:
		return fmt.Sprintf("input[%d]: no function_call with call_id %q comes before this output", f.Index, f.CallID)
	}
	return fmt.Sprintf("input[%d]: call_id %q: %s", f.Index, f.CallID, f.Rule)
}

// CheckHistory returns every place where history breaks a HistoryRule, by position; none when it is sound. It checks any history, with or without statuses. Request.Validate applies it only to a request that uses them.
func CheckHistory(history []Item) []HistoryFinding {
	type call struct {
		id             string
		index          int
		reported, done bool
	}
	var findings []HistoryFinding
	byID := map[string]*call{}
	var lastReply []*call
	replyEnded := false
	endTurn := func() {
		for _, c := range lastReply {
			if !c.reported {
				findings = append(findings, HistoryFinding{Rule: CallWithoutOutput, CallID: c.id, Index: c.index})
			}
		}
		lastReply, replyEnded = nil, false
	}
	for i, it := range history {
		if !fromModel(it) {
			replyEnded = true
		} else if replyEnded {
			endTurn()
		}
		switch v := it.(type) {
		case *FunctionCall:
			c := &call{id: v.CallID, index: i}
			byID[v.CallID] = c
			lastReply = append(lastReply, c)
		case *FunctionCallOutput:
			switch c := byID[v.CallID]; {
			case c == nil:
				findings = append(findings, HistoryFinding{Rule: OutputWithoutCall, CallID: v.CallID, Index: i})
			case c.done:
				findings = append(findings, HistoryFinding{Rule: OutputAfterFinal, CallID: v.CallID, Index: i})
			default:
				c.reported, c.done = true, v.Status != StatusInProgress
			}
		}
	}
	endTurn()
	slices.SortFunc(findings, func(a, b HistoryFinding) int { return cmp.Compare(a.Index, b.Index) })
	return findings
}

// fromModel reports whether it belongs to a model's reply. Everything else is what the harness adds between two replies.
func fromModel(it Item) bool {
	switch v := it.(type) {
	case *FunctionCallOutput:
		return false
	case *Message:
		return v.Role == RoleAssistant
	}
	return true
}
