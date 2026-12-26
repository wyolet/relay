package pipeline

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/keypool"
	"github.com/wyolet/relay/app/limits"
	"github.com/wyolet/relay/app/plan"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/catalogkind/ratelimit"
	"github.com/wyolet/relay/pkg/lifecycle"
	sdkusage "github.com/wyolet/relay/sdk/usage"
)

// attempt is one credential called (or about to be) with the upstream counters it holds.
type attempt struct {
	hop  *plan.RouteHop
	slot *plan.KeySlot
	cand keypool.Candidate
	res  limits.Reservation
	// reached is set once a call may have reached the upstream: its charge then stands.
	reached bool
}

// runState is what one Run holds: the caller's reservation and the attempt in flight.
type runState struct {
	caller   limits.Reservation
	callerCS []limits.Counter
	// callerReached is set once any attempt under the caller's hold may have reached the upstream.
	callerReached bool
	// cur points at att while an attempt is held; one allocation serves every attempt of the request.
	cur *attempt
	att attempt
	// host is the last host called, for the reachability record of a failure.
	host *host.Host
	// body is what bodyHop's attempts send, with the keys HopBody dropped from it; adapter calls them in shape, and reads the served response in post-flight.
	bodyHop     *plan.RouteHop
	body        []byte
	bodyDropped []string
	adapter     Adapter
	shape       adapters.Name
}

// bodyFor sets st.body to what hop is sent and st.adapter to what calls it, asking req.HopBody once per hop. After an error hop must not be called.
func (st *runState) bodyFor(req *Request, hop *plan.RouteHop) (err error) {
	if st.bodyHop == hop {
		return nil
	}
	st.adapter, st.shape = req.hopCall(hop)
	st.bodyHop, st.body, st.bodyDropped = hop, req.Body, nil
	if req.HopBody != nil {
		st.body, st.bodyDropped, err = req.HopBody(hop, st.shape, req.Body)
	}
	return err
}

// hopCall returns the adapter that calls hop and the shape it is called in: the hop's own with HopAdapters set, else the request's.
func (req *Request) hopCall(hop *plan.RouteHop) (Adapter, adapters.Name) {
	if req.HopAdapters != nil {
		name := hop.Binding.Spec.Adapter
		if a := req.HopAdapters.PipelineAdapter(name); a != nil {
			return a, name
		}
	}
	return req.Adapter, req.BodyShape
}

// Run orchestrates one request over req.Hops. Caller MUST Close the returned Result.Body to release the connection and trigger post-flight.
//
// A refusal on a caller counter ends the request; one on an upstream counter skips that credential (cooling its account when the account's counter refused) and the walk goes on. An upstream 429 on a credential in an explicit (not default) account cools the account for the request's model, so the walk skips the account's other credentials. Reservations never reaching the upstream are released, ones that reached it and failed are settled with no usage, and the served one is settled in post-flight with the real tokens and cost.
func (p *Pipeline) Run(ctx context.Context, req *Request) (res *Result, err error) {
	st := &runState{}
	defer func() {
		if err != nil {
			// Settled before the error returns, so a caller retrying at once never finds its own hold.
			st.abandon()
			p.Lifecycle.PostFlight(func() { p.fireFailure(req, st.host, err) })
		}
	}()

	if req.Adapter == nil {
		return nil, ErrAdapterMissing
	}
	slots := 0
	for i := range req.Hops {
		slots += len(req.Hops[i].Slots)
	}
	if slots == 0 {
		return nil, ErrNoKeys
	}
	if p.Limiter == nil {
		return nil, ErrLimiterMissing
	}
	maxAttempts := req.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultMaxAttempts
	}
	maxAttempts = min(maxAttempts, slots)
	modelID := ""
	if req.Model != nil {
		modelID = req.Model.Meta.ID
	}

	var (
		attempts int // credentials called upstream (a same-credential retry doesn't count)
		limited  *UpstreamLimitedError
		pickErr  error
		bodyErr  error // a hop's body could not be written
		// Last upstream response observed during retry, carried into the final error: without it "all keys exhausted" hides both the reason upstream rejected (auth? quota? bad model?) and the backoff/rate-limit headers the caller needs to pace its retry.
		lastStatus int
		lastHeader http.Header
		lastBody   []byte
		lastCut    bool // lastBody is not all the upstream sent
		lastHop    *plan.RouteHop
		connected  bool // a candidate accepted a connection
	)
hops:
	for hi := range req.Hops {
		hop := &req.Hops[hi]
		if len(hop.Slots) == 0 {
			continue
		}
		// A new caller hold rides with the hop's first pick when the limiter can queue it; otherwise it is taken before any pick.
		admitter := p.batchAdmitter()
		holdWithPick := admitter != nil && attempts < maxAttempts && st.needsHold(hop)
		if !holdWithPick {
			if err = p.holdCaller(ctx, st, hop); err != nil {
				return nil, err
			}
		}
		// Most hops hold a few credentials: their exclusions fit a stack buffer.
		var exBuf [8]bool
		var excluded []bool
		if n := len(hop.Slots); n <= len(exBuf) {
			excluded = exBuf[:n]
		} else {
			excluded = make([]bool, n)
		}
		for attempts < maxAttempts {
			if cerr := ctx.Err(); cerr != nil {
				return nil, cerr
			}
			var (
				i    int
				cand keypool.Candidate
				perr error
			)
			if holdWithPick {
				holdWithPick = false
				if i, cand, perr, err = p.holdCallerAndPick(ctx, st, hop, admitter, modelID, excluded, &limited); err != nil {
					return nil, err
				}
			} else {
				i, cand, perr = p.pick(ctx, hop, modelID, excluded, &limited)
			}
			if i < 0 {
				if perr != nil {
					pickErr = perr
				}
				continue hops
			}
			slot := hop.Slots[i]
			upRes, aerr := p.Limiter.Admit(ctx, hop.UpstreamCounters(i), limits.Usage{})
			if aerr != nil {
				var refused *limits.Refused
				if !errors.As(aerr, &refused) {
					return nil, aerr // a limit that cannot be checked refuses
				}
				// Upstream counters only: the caller's were checked by holdCaller.
				coolAccount(slot, refused)
				limited = noteLimited(limited, refused.RetryAfter, refused)
				excluded[i] = true
				continue
			}
			st.att = attempt{hop: hop, slot: slot, cand: cand, res: upRes}
			st.cur = &st.att
			if berr := st.bodyFor(req, hop); berr != nil {
				bodyErr = berr
				st.cur.close()
				st.cur = nil
				continue hops
			}
			attempts++
			st.host = hop.Host
			stampAttempt(req.Lifecycle, st.cur, attempts)

			canFailOver := attempts < maxAttempts && (untried(excluded, i) || slotsAfter(req.Hops, hi))
			action, rerr := p.callSlot(ctx, req, st, hop, i, modelID, canFailOver)
			if rerr.result != nil {
				return rerr.result, nil
			}
			if rerr.status != 0 {
				lastStatus, lastHeader, lastBody, lastCut, lastHop = rerr.status, rerr.header, rerr.body, rerr.bodyTruncated, hop
			}
			connected = connected || action != actNextHop
			switch action {
			case actNextKey:
				st.closeAttempt(p.Lifecycle)
				excluded[i] = true
			case actNextHop:
				// Released before moving on, not detached: when no hop is left the error returns next, and a caller retrying at once must not meet its own hold.
				st.cur.close()
				st.cur = nil
				err = rerr.err
				continue hops
			default: // actStop
				err = rerr.err
				break hops
			}
		}
		break
	}

	if err == nil && attempts == 0 {
		switch {
		case limited != nil:
			return nil, limited
		case pickErr != nil:
			return nil, pickErr
		case bodyErr != nil:
			return nil, &UnwritableBodyError{Cause: bodyErr}
		}
	}
	if err == nil {
		err = ErrAllKeysExhausted
	}
	// An upstream that answered is the caller's verdict, not another hop's configuration fault: host_misconfigured answers only a route where none connected.
	if _, ok := errors.AsType[*PathPlaceholderError](err); ok && connected {
		err = ErrAllKeysExhausted
	}
	if errors.Is(err, ErrAllKeysExhausted) && lastStatus != 0 {
		err = &UpstreamFailureError{Status: lastStatus, Header: lastHeader, Body: lastBody, BodyTruncated: lastCut, Hop: lastHop, Cause: err}
	}
	var unreachable *UpstreamUnreachableError
	if errors.As(err, &unreachable) {
		unreachable.NoneConnected = !connected
	}
	return nil, err
}

type attemptAction int

const (
	actNextKey attemptAction = iota // fail over to another credential of the hop
	actNextHop                      // the hop's host is unreachable or its path unfilled: go on to the next hop
	actStop                         // stop; surface the upstream error
)

// callOutcome is what calling one slot ended with: a result to return, or the error and last upstream response to carry on.
type callOutcome struct {
	result *Result
	err    error
	status int
	header http.Header
	body   []byte
	// bodyTruncated is set when the upstream sent more than body retains.
	bodyTruncated bool
}

// callSlot calls the attempt's credential until it serves, fails over or stops: a dial failure re-dials the same host with a short backoff (the host's problem, not the key's), and a healed secret retries the same credential.
func (p *Pipeline) callSlot(ctx context.Context, req *Request, st *runState, hop *plan.RouteHop, i int, modelID string, canFailOver bool) (attemptAction, callOutcome) {
	slot := hop.Slots[i]
	keyValue := slot.Credential.Resolved
	// An OAuth-kind credential authenticates differently upstream; the adapter picks the auth variant per credential, so a failover between kinds authenticates each correctly.
	oauth := slot.Credential.Spec.ValueFrom.Kind == hostkey.ValueKindOAuth
	upstreamModel := hop.UpstreamModel
	if upstreamModel == "" {
		upstreamModel = req.UpstreamModel
	}
	connAttempts := 0
	a := st.adapter
	up := Upstream{BaseURL: hop.Host.Spec.BaseURL, Path: hop.Host.Spec.PathFor(st.shape), Backend: hop.Host.Spec.Backend}
	var out callOutcome
	for {
		req.Lifecycle.MarkUpstreamStart()
		call := newUpstreamCall(ctx, callTimeout(a, req.Stream))
		resp, err := a.Call(call.ctx, up, keyValue, st.body, req.Headers, upstreamModel, req.Stream, oauth)
		if err == nil && resp != nil && !shouldRetry(a, resp) {
			call.accepted.Store(true)
			st.cur.reached, st.callerReached = true, true
			p.observeOrg(a, slot, resp.Header)
			out.result = p.makeResult(req, st, resp, call)
			return actStop, out
		}
		// Every credential of the hop would build the same path, and the host was never dialled.
		if unfilled, ok := errors.AsType[*PathPlaceholderError](err); ok {
			unfilled.Host = hop.Host.Meta.Name
			call.release()
			out.err = err
			return actNextHop, out
		}
		// A caller leaving mid-call can surface as a broken pipe or a reset instead of the context error; either way the key did nothing wrong.
		if cerr := ctx.Err(); err != nil && cerr != nil && !errors.Is(err, cerr) {
			err = fmt.Errorf("%w: %w", cerr, err)
		}
		retry, kind, retryAfter := classify(a, resp, err)
		if kind != keypool.FailureUpstreamUnreachable {
			st.cur.reached, st.callerReached = true, true
		}
		if resp != nil {
			out.status = resp.StatusCode
			out.header = resp.Header.Clone()
			out.body, out.bodyTruncated = readBodyCapped(resp, maxUpstreamErrorBody)
		}
		call.release()
		out.err = err

		if kind == keypool.FailureUpstreamUnreachable {
			connAttempts++
			if connAttempts < maxConnAttempts {
				if werr := sleepCtx(ctx, connBackoff(connAttempts)); werr != nil {
					out.err = werr
					return actStop, out
				}
				continue // same credential and reservation, same host
			}
			out.err = &UpstreamUnreachableError{Host: hop.Host.Meta.Name, Attempts: connAttempts, Cause: err}
			return actNextHop, out
		}

		action, fresh := p.handleFailure(ctx, st.cur, modelID, retry, kind, retryAfter, retry && canFailOver)
		if action == actRetrySame {
			keyValue = fresh
			continue
		}
		if action == actStop {
			out.err = err
		}
		return action, out
	}
}

// observeOrg hands Orgs the organization a served response names for the slot's credential. A credential outside any account has no siblings to disagree with.
func (p *Pipeline) observeOrg(a Adapter, s *plan.KeySlot, h http.Header) {
	if p.Orgs == nil || s.Account == nil {
		return
	}
	r, ok := a.(OrgReader)
	if !ok {
		return
	}
	if org := r.OrgID(h); org != "" {
		p.Orgs.ObserveOrg(s.Account.Account.Meta.ID, s.Credential.Meta.ID, org)
	}
}

// actRetrySame retries the same credential with a healed secret; only handleFailure returns it.
const actRetrySame attemptAction = -1

// handleFailure decides what to do after a failed call. Non-retryable failures stop without touching the breaker (a 400 isn't the key's fault). For retryable ones it consults the KeyAgent when set; the breaker write is issued on every path that abandons the credential and skipped on a heal-retry, and skipped for a rate limit that cooled the credential's account instead. The write runs detached: the next attempt excludes the credential itself, so it never waits on it.
func (p *Pipeline) handleFailure(ctx context.Context, a *attempt, modelID string, retry bool, kind keypool.FailureKind, retryAfter time.Duration, more bool) (attemptAction, string) {
	if !retry {
		return actStop, ""
	}
	toBreaker := !coolAccountModel(a.slot, modelID, kind, retryAfter)
	if p.KeyAgent != nil {
		switch v, fresh := p.KeyAgent.OnFailure(ctx, a.slot.Credential.Meta.ID, kind, more); v {
		case keypool.VerdictRetry:
			return actRetrySame, fresh
		case keypool.VerdictFail:
			if toBreaker {
				p.recordFailure(ctx, a.slot, kind, retryAfter)
			}
			return actStop, ""
		}
	}
	if toBreaker {
		p.recordFailure(ctx, a.slot, kind, retryAfter)
	}
	return actNextKey, ""
}

const (
	// rateLimitCooldown is how long an upstream 429 without Retry-After cools its account for the model: the longest wait the breaker counts as a short rate limit.
	rateLimitCooldown = 5 * time.Second
	// maxRateLimitCooldown caps it: the cooldown lives on this pod only, and a request after it ends relearns a limit that still holds at the cost of one upstream call.
	maxRateLimitCooldown = time.Minute
)

// coolAccountModel cools the slot's account for the model on an upstream rate limit and reports whether it did. An explicit account's credentials share its capacity, so a sibling would meet the same 429. A credential with no account, or in an account relay grouped by owner and host (not known to share capacity), is left to its own breaker so its siblings still fail over.
func coolAccountModel(s *plan.KeySlot, modelID string, kind keypool.FailureKind, retryAfter time.Duration) bool {
	if s.Account == nil || s.Account.GroupedByRelay || (kind != keypool.FailureRateLimitShort && kind != keypool.FailureRateLimitLong) {
		return false
	}
	if retryAfter <= 0 {
		retryAfter = rateLimitCooldown
	}
	now := time.Now()
	s.Account.Cooldown.ExtendModel(modelID, now.Add(min(retryAfter, maxRateLimitCooldown)).UnixMilli(), now.UnixMilli())
	return true
}

func (p *Pipeline) recordFailure(ctx context.Context, s *plan.KeySlot, kind keypool.FailureKind, retryAfter time.Duration) {
	if sel := p.postSelector(); sel != nil {
		p.Lifecycle.PostFlight(func() { sel.RecordFailure(ctx, s.Credential.KeyHash, kind, retryAfter) })
	}
}

func (p *Pipeline) postSelector() *keypool.Selector {
	if p.PostSelector != nil {
		return p.PostSelector
	}
	return p.Selector
}

// slotsAfter reports whether a hop after hi has a credential.
func slotsAfter(hops []plan.RouteHop, hi int) bool {
	for j := hi + 1; j < len(hops); j++ {
		if len(hops[j].Slots) > 0 {
			return true
		}
	}
	return false
}

// untried reports whether the hop has a credential besides i not yet excluded.
func untried(excluded []bool, i int) bool {
	for j, x := range excluded {
		if j != i && !x {
			return true
		}
	}
	return false
}

// holdCaller holds the caller's counters for hop, keeping the hold it has when the counters are the same (they differ only for caller rules scoped to models at a host).
func (p *Pipeline) holdCaller(ctx context.Context, st *runState, hop *plan.RouteHop) error {
	if !st.needsHold(hop) {
		return nil
	}
	cs := hop.CallerCounters()
	st.releaseCaller()
	res, err := p.Limiter.Admit(ctx, cs, limits.Usage{})
	if err != nil {
		return callerHoldError(err)
	}
	st.caller, st.callerCS = res, cs
	return nil
}

// needsHold reports whether hop's caller counters differ from the ones held.
func (st *runState) needsHold(hop *plan.RouteHop) bool {
	return st.caller == nil || !sameCounters(st.callerCS, hop.CallerCounters())
}

func callerHoldError(err error) error {
	var refused *limits.Refused
	if errors.As(err, &refused) {
		return &CallerLimitedError{Refused: refused}
	}
	return err
}

// batchAdmitter returns the limiter as a BatchAdmitter when a caller hold can share the pick's round trip: the limiter queues on a batch and a selector makes the pick. Both run on one store in every composition.
func (p *Pipeline) batchAdmitter() limits.BatchAdmitter {
	if p.Selector == nil {
		return nil
	}
	a, _ := p.Limiter.(limits.BatchAdmitter)
	return a
}

func sameCounters(a, b []limits.Counter) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Group != b[i].Group {
			return false
		}
	}
	return true
}

// pick returns the index in hop.Slots of the credential to call next and the breaker record it was picked on; -1 when none is left. Excluded slots are skipped, and so are slots whose account is cooling for modelID, noting when it ends on lim.
func (p *Pipeline) pick(ctx context.Context, hop *plan.RouteHop, modelID string, excluded []bool, lim **UpstreamLimitedError) (int, keypool.Candidate, error) {
	c := pickCandidates(hop, modelID, excluded, lim)
	if len(c.keys) == 0 {
		return -1, keypool.Candidate{}, nil
	}
	if p.Selector == nil {
		return c.slot(0), keypool.Candidate{Key: c.keys[0]}, nil
	}
	picked, err := p.Selector.PickCandidate(ctx, pickScope(hop), hop.Pool.Selection, c.keys, nil)
	return c.slotOf(picked, err)
}

// candidates are the credentials of a hop a pick chooses from, with their slot indexes when they are not the whole hop.
type candidates struct {
	keys []*hostkey.HostKey
	at   []int
}

// pickCandidates lists the slots of hop a pick may choose: not excluded, and not in an account cooling for modelID, noting when the cooling ends on lim.
func pickCandidates(hop *plan.RouteHop, modelID string, excluded []bool, lim **UpstreamLimitedError) candidates {
	nowMs := time.Now().UnixMilli()
	// The common pick is over the whole hop: its own credential list then serves, and no slice is built.
	if len(hop.Credentials) == len(hop.Slots) && !skipsAny(hop, modelID, excluded, nowMs) {
		return candidates{keys: hop.Credentials}
	}
	c := candidates{keys: make([]*hostkey.HostKey, 0, len(hop.Slots)), at: make([]int, 0, len(hop.Slots))}
	for i, s := range hop.Slots {
		if excluded[i] {
			continue
		}
		if s.Account != nil {
			if until := s.Account.Cooldown.Until(modelID); nowMs < until {
				*lim = noteLimited(*lim, time.Duration(until-nowMs)*time.Millisecond, nil)
				continue
			}
		}
		c.keys = append(c.keys, s.Credential)
		c.at = append(c.at, i)
	}
	return c
}

func (c candidates) slot(j int) int {
	if c.at == nil {
		return j
	}
	return c.at[j]
}

// slotOf maps the selector's pick to its slot index; -1 when the pick failed.
func (c candidates) slotOf(picked keypool.Candidate, err error) (int, keypool.Candidate, error) {
	if err != nil {
		return -1, keypool.Candidate{}, err
	}
	for j, k := range c.keys {
		if k == picked.Key {
			return c.slot(j), picked, nil
		}
	}
	return -1, keypool.Candidate{}, keypool.ErrNoHealthyKeys
}

// holdCallerAndPick takes a new caller hold for hop and makes the hop's first pick, the hold's scripts and the pick's breaker reads in one round trip. A refused or failed hold returns its error alone and the pick is never made: its reads went out, but no probe is claimed and only a round-robin rotation moved.
func (p *Pipeline) holdCallerAndPick(ctx context.Context, st *runState, hop *plan.RouteHop, admitter limits.BatchAdmitter, modelID string, excluded []bool, lim **UpstreamLimitedError) (int, keypool.Candidate, error, error) {
	c := pickCandidates(hop, modelID, excluded, lim)
	if len(c.keys) == 0 {
		return -1, keypool.Candidate{}, nil, p.holdCaller(ctx, st, hop)
	}
	cs := hop.CallerCounters()
	st.releaseCaller()
	scope, algo := pickScope(hop), hop.Pool.Selection
	b := p.Selector.NewBatch(keypool.PickOps(algo, len(c.keys)) + 2)
	held, err := admitter.PrepareAdmit(b, cs)
	if err != nil {
		return -1, keypool.Candidate{}, nil, callerHoldError(err)
	}
	pp := p.Selector.PreparePick(b, scope, algo, c.keys, nil)
	b.Exec(ctx)
	res, err := held.Finish(ctx)
	if err != nil {
		return -1, keypool.Candidate{}, nil, callerHoldError(err)
	}
	st.caller, st.callerCS = res, cs
	i, cand, perr := c.slotOf(pp.Finish(ctx))
	return i, cand, perr, nil
}

// skipsAny reports whether a pick over hop must leave a slot out: excluded, or its account cooling for modelID.
func skipsAny(hop *plan.RouteHop, modelID string, excluded []bool, nowMs int64) bool {
	for i, s := range hop.Slots {
		if excluded[i] || (s.Account != nil && s.Account.Cooldown.Cooled(nowMs, modelID)) {
			return true
		}
	}
	return false
}

// pickScope keys a hop's rotation state by its pool, so every caller drawing on one pool shares one rotation; a credential linked on its own has nothing to rotate.
func pickScope(hop *plan.RouteHop) string {
	if hop.Pool.Pool != nil {
		return hop.Pool.Pool.Meta.ID
	}
	return hop.Slots[0].Credential.Meta.ID
}

// coolAccount skips the slot's account on this pod until the refused account counter frees up: every credential of the account shares that ceiling. A shared account's own limit holds only for its holders, so it cools nothing.
func coolAccount(s *plan.KeySlot, r *limits.Refused) {
	if s.Account == nil || !coolsAccount(r.Counter) || !s.CountsOnAccount(r.Counter) || r.RetryAfter <= 0 {
		return
	}
	s.Account.Cooldown.Extend(time.Now().Add(r.RetryAfter).UnixMilli())
}

// coolsAccount reports a refusal that holds for every request to the account until its retry-after: an account-wide request or token window. A model-scoped rule refuses only its model, a rule counted per lane only that lane, a concurrency lease frees when a request ends, and a budget answers to cap edits, so those are asked again per request.
func coolsAccount(c *limits.Counter) bool {
	return c.Rung == limits.RungAccount && c.Kind == limits.KindRule && c.ModelID == "" && c.Lane == "" && c.Rule.Meter != ratelimit.MeterConcurrency
}

// noteLimited keeps the earliest time any refused or cooled credential frees up.
func noteLimited(cur *UpstreamLimitedError, after time.Duration, r *limits.Refused) *UpstreamLimitedError {
	if cur == nil {
		return &UpstreamLimitedError{RetryAfter: after, Refused: r}
	}
	if after < cur.RetryAfter {
		cur.RetryAfter = after
	}
	if r != nil {
		cur.Refused = r
	}
	return cur
}

// stampAttempt records the attempt on the lifecycle before the call: a stream session builds its usage row at stream end, before post-flight runs, and a failure never reaches it.
func stampAttempt(lc *lifecycle.Context, a *attempt, attempts int) {
	if lc == nil {
		return
	}
	lc.Attempts = attempts
	lc.HostKeyID = a.slot.Credential.KeyHash
	lc.HostKeyRowID = a.slot.Credential.Meta.ID
	lc.HostID, lc.HostName = a.hop.Host.Meta.ID, a.hop.Host.Meta.Name
	lc.PoolID, lc.AccountID, lc.ViaAccountID = "", "", ""
	if a.hop.Pool.Pool != nil {
		lc.PoolID = a.hop.Pool.Pool.Meta.ID
	}
	if a.slot.Account != nil {
		lc.AccountID = a.slot.Account.Account.Meta.ID
	}
	if via := a.slot.Via.Account; via != nil {
		lc.ViaAccountID = via.Meta.ID
	}
	lc.PricingID, lc.PricingName = "", ""
	if pr := a.hop.Pricing; pr != nil {
		lc.PricingID, lc.PricingName = pr.Meta.ID, pr.Meta.Name
	}
}

// closeAttempt settles the reservation of an attempt the walk moves on from: kept when the call may have reached the upstream, released otherwise. Detached: the next attempt does not wait on it.
func (st *runState) closeAttempt(reg *lifecycle.Registry) {
	if st.cur == nil || st.cur.res == nil {
		st.cur = nil
		return
	}
	// A copy: the next attempt reuses st.att while this one settles.
	a := *st.cur
	st.cur = nil
	reg.PostFlight(a.close)
}

func (a *attempt) close() {
	if a.reached {
		a.res.Settle(limits.Usage{})
		return
	}
	a.res.Release()
}

func (st *runState) releaseCaller() {
	if st.caller == nil {
		return
	}
	if st.callerReached {
		st.caller.Settle(limits.Usage{})
	} else {
		st.caller.Release()
	}
	st.caller, st.callerCS, st.callerReached = nil, nil, false
}

// abandon settles everything a failed request still holds.
func (st *runState) abandon() {
	if a := st.cur; a != nil && a.res != nil {
		a.close()
		st.cur = nil
	}
	st.releaseCaller()
}

// settle charges the served attempt and the caller with the real usage.
func (st *runState) settle(u limits.Usage) {
	if st.cur.res != nil {
		st.cur.res.Settle(u)
	}
	if st.caller != nil {
		st.caller.Settle(u)
	}
}

// cost prices tokens at the served hop's pricing, at the service tier the upstream reported when it reported one; 0 when the hop is unpriced.
func (st *runState) cost(lc *lifecycle.Context, tokens sdkusage.Tokens) int64 {
	pr := st.cur.hop.Pricing
	if pr == nil || len(tokens) == 0 {
		return 0
	}
	tier := ""
	if s, ok := lc.ResponseSummary(); ok {
		tier = s.ServiceTier
	}
	nanos, _, ok := pr.CostNanosForServiceTier(tokens, tier)
	if !ok {
		return 0
	}
	return nanos
}
