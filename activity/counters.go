// Package activity counts what routes report for their servers: wake
// requests (status.wakeRequests) and player activity (status.activity).
package activity

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/routing"
)

const (
	// wakeInterval is the contract's per-replica, per-route minimum time
	// between wakeRequests increments.
	wakeInterval       = 10 * time.Second
	maxConflictRetries = 5
	// maxBackoff bounds the wait before writing a route again after the API
	// server refused its write or failed it with a server error.
	maxBackoff = time.Minute
	// writeTimeout bounds one route's write, its conflict retries included.
	writeTimeout = 5 * time.Second
	maxWrites    = 8
)

// errWriteTimeout ends a write that ran out its own timeout.
var errWriteTimeout = errors.New("route counter write timed out")

// Counters maintains status.wakeRequests and status.activity. Any replica
// increments them, with optimistic concurrency and retries on conflicts.
type Counters struct {
	opts Options

	mu     sync.Mutex
	routes map[types.UID]*routeCounter
	kick   chan struct{}
	peers  map[string]peerActivity
	// closed is set when Start's context ends; nothing starts timers
	// afterwards.
	closed bool

	// slots holds a token for each write in flight.
	slots  chan struct{}
	writes sync.WaitGroup
}

type routeCounter struct {
	ref routing.RouteRef

	lastWake  time.Time
	wakeTimer *time.Timer

	interval time.Duration
	// stopTick ends the activity ticker and its cache reads.
	stopTick context.CancelFunc
	// bound is set while this replica serves the route and the route asks
	// for activity. Without it, the ticker only reports sessions that
	// outlived the route's listener.
	bound  bool
	active int
	// resync asks the next flush to match the ticker of an unbound route
	// with counted sessions to the cached route's activity interval.
	resync bool
	*heartbeat
	wake, activeInc int64

	writing bool
	// failed is set from a write that ran out its timeout until a write
	// succeeds.
	failed   bool
	retryAt  time.Time
	lastCode int32 // report a changed API failure even during backoff
	// backoff is the wait after the last of the refusals and server errors
	// since the route's last successful write.
	backoff time.Duration
}

func (rc *routeCounter) pending() bool { return rc.wake > 0 || rc.report > 0 || rc.activeInc > 0 }

// Options separates cached reads from the live API reader used after write conflicts.
type Options struct {
	Client    client.Client
	Cache     client.Reader
	APIReader client.Reader
	// LeaseName excludes our own Lease from the scope-filtered cache.
	LeaseName     string
	LeaseDuration time.Duration
	// IntervalOverride replaces every activityReportInterval (tests).
	IntervalOverride time.Duration
	// WriteFailures counts failed writes, including retries; nil counts none.
	WriteFailures prometheus.Counter
	Log           *slog.Logger
}

// New allocates per-replica counters. Start owns the flush loop.
func New(opts Options) *Counters {
	return &Counters{opts: opts, routes: map[types.UID]*routeCounter{}, kick: make(chan struct{}, 1),
		slots: make(chan struct{}, maxWrites)}
}

func (c *Counters) get(ref routing.RouteRef) *routeCounter {
	rc := c.routes[ref.UID]
	if rc == nil {
		rc = &routeCounter{ref: ref, heartbeat: &heartbeat{}}
		c.routes[ref.UID] = rc
	}
	return rc
}

func (c *Counters) signal() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// WakeRequested increments at once after a quiet period; joins within
// wakeInterval of an increment are folded into one increment when the
// interval ends, so an increment follows every join.
func (c *Counters) WakeRequested(ref routing.RouteRef) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	rc := c.get(ref)
	if rc.wakeTimer != nil {
		return
	}
	now := time.Now()
	if rc.lastWake.IsZero() || now.Sub(rc.lastWake) >= wakeInterval {
		rc.lastWake = now
		rc.wake++
		c.signal()
		return
	}
	rc.wakeTimer = time.AfterFunc(rc.lastWake.Add(wakeInterval).Sub(now), func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		rc.wakeTimer = nil
		rc.lastWake = time.Now()
		rc.wake++
		c.signal()
	})
}

// SessionCounted returns an idempotent release function for the end of this session.
func (c *Counters) SessionCounted(ref routing.RouteRef) func() {
	c.mu.Lock()
	rc := c.get(ref)
	rc.active++
	if rc.active == 1 {
		// Report occupancy without waiting for the next tick. The writer
		// checks whether the route still requests activity.
		rc.activeInc++
		c.signal()
	}
	if !rc.bound && rc.stopTick == nil {
		rc.resync = true
		c.signal()
	}
	c.mu.Unlock()
	return sync.OnceFunc(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		rc.active--
		if rc.active == 0 {
			// The end of activity is visible within one write, also before
			// an unbound route's ticker started: the write keeps it only if
			// the route asks for activity.
			rc.activeInc++
			c.signal()
			if !rc.bound {
				c.stopTickerLocked(rc)
			}
		}
	})
}

// Sync takes each applied snapshot: it starts and stops the activity
// tickers to match the routes' activityReportInterval. A route that lost
// its binding keeps a ticker at its cached interval while counted sessions
// remain. Every route change ends in a Sync.
func (c *Counters) Sync(next *routing.Snapshot) {
	if next == nil {
		next = &routing.Snapshot{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	for uid, rc := range c.routes {
		b := next.Bindings[rc.ref.NamespacedName]
		// A recreated route may have the same name but different sessions.
		served := b != nil && b.Route.UID == uid
		bound := served && b.ActivityInterval > 0
		if bound && !rc.bound {
			// A ticker kept running unbound has not followed the reports.
			rc.reportBaseline = b.ReportSequence
		}
		rc.bound = bound
		if !bound {
			rc.syncHeartbeat(nil, 0)
		}
		switch {
		case bound:
			if rc.interval != c.interval(b) {
				c.stopTickerLocked(rc)
			}
		case served || rc.active == 0:
			c.stopTickerLocked(rc)
		default:
			rc.resync = true
			c.signal()
		}
		if !bound && rc.active == 0 && !rc.pending() && rc.wakeTimer == nil &&
			(rc.lastWake.IsZero() || time.Since(rc.lastWake) > wakeInterval) {
			delete(c.routes, uid)
		}
	}
	for _, b := range next.Bindings {
		if b.ActivityInterval == 0 {
			continue
		}
		rc := c.get(b.Route)
		rc.syncHeartbeat(next.Routes[b.Route.NamespacedName], b.ReportSequence)
		rc.bound = true
		if rc.stopTick == nil {
			c.startTickerLocked(rc, c.interval(b), b.ReportSequence)
		}
	}
}

func (c *Counters) interval(b *routing.Binding) time.Duration {
	return cmp.Or(c.opts.IntervalOverride, b.ActivityInterval)
}

func (c *Counters) stopTickerLocked(rc *routeCounter) {
	if rc.stopTick != nil {
		rc.stopTick()
		rc.stopTick = nil
	}
	rc.interval = 0
}

func (c *Counters) startTickerLocked(rc *routeCounter, interval time.Duration, baseline int64) {
	ctx, stop := context.WithCancel(context.Background())
	rc.interval = interval
	rc.stopTick = stop
	rc.reportBaseline = baseline
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				c.tick(ctx, rc)
			}
		}
	}()
}

func (c *Counters) tick(ctx context.Context, rc *routeCounter) {
	r := c.cachedRoute(ctx, rc.ref)
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	switch {
	case !rc.bound:
		// Only the sessions count: this replica cannot tell that the route
		// is idle.
	case rc.covered(r):
		// Another replica reported in this interval.
		rc.reportBaseline = r.Status.Activity.ReportSequence
	default:
		peerActive, overflow := c.peerActivity(rc.ref.UID)
		// An overflow cannot identify individual routes. Withhold idle
		// reports until we can distinguish them again.
		if !overflow || peerActive || rc.active > 0 {
			rc.report++
			if peerActive && rc.active == 0 {
				rc.activeInc++
			}
		}
	}
	if rc.active > 0 {
		rc.activeInc++
	}
	c.signal()
}

// cachedRoute returns the cached route of ref, or nil when the cache holds
// none of this incarnation.
func (c *Counters) cachedRoute(ctx context.Context, ref routing.RouteRef) *gatewayv1alpha1.MinecraftRoute {
	var r gatewayv1alpha1.MinecraftRoute
	if err := c.opts.Cache.Get(ctx, ref.NamespacedName, &r); err != nil || r.UID != ref.UID {
		return nil
	}
	return &r
}

// Start writes pending increments until ctx ends. Then it stops counting
// and, with a context of its own, writes what is owed: each wake when its
// interval ends, and everything else at once.
func (c *Counters) Start(ctx context.Context) error {
	// Starting the Lease informer can block. Keep wake and activity writes
	// independent of its initial sync and join the reader before final flush.
	if c.opts.LeaseName != "" {
		c.writes.Go(func() { wait.UntilWithContext(ctx, c.refreshPeers, time.Second) })
	}
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			c.stop(context.WithoutCancel(ctx), t)
			return nil
		case <-c.kick:
		case <-t.C:
		}
		c.flush(ctx)
	}
}

func (c *Counters) stop(ctx context.Context, t *time.Ticker) {
	c.mu.Lock()
	c.closed = true
	for _, rc := range c.routes {
		c.stopTickerLocked(rc)
	}
	c.mu.Unlock()
	c.writes.Wait()
	until := time.Now()
	c.mu.Lock()
	for _, rc := range c.routes {
		rc.retryAt = time.Time{}
		if due := rc.lastWake.Add(wakeInterval); rc.wakeTimer != nil && due.After(until) {
			until = due
		}
	}
	c.mu.Unlock()
	// The owed routes share one write timeout after the last wake is due,
	// so the final flush fits the Pod termination grace period after a full drain.
	ctx, cancel := context.WithDeadline(ctx, until.Add(writeTimeout))
	defer cancel()
	for {
		c.flush(ctx)
		if !c.owed() {
			break
		}
		select {
		case <-c.kick:
		case <-t.C:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	c.writes.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, rc := range c.routes {
		if rc.wakeTimer != nil {
			rc.wakeTimer.Stop()
			rc.wakeTimer = nil
		}
	}
}

// owed reports a wake not yet due, a write in flight, or increments not
// written yet, also those waiting for a retry.
func (c *Counters) owed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, rc := range c.routes {
		if rc.wakeTimer != nil || rc.writing || rc.pending() {
			return true
		}
	}
	return false
}

// flush starts a write for each route with pending increments, one at a
// time per route and up to maxWrites at once, so that no route waits for
// another's; a write that ends asks for another flush. Routes whose writes
// time out come last and take at most half of the writes, so that routes
// the API server does not answer cannot hold up the others.
func (c *Counters) flush(ctx context.Context) {
	now := time.Now()
	c.mu.Lock()
	var due, retries, resync []*routeCounter
	start := func(rc *routeCounter) bool {
		select {
		case c.slots <- struct{}{}:
			rc.writing = true
			due = append(due, rc)
			return true
		default:
			return false
		}
	}
	failing := 0
	for _, rc := range c.routes {
		switch {
		case rc.writing:
			if rc.failed {
				failing++
			}
		case !rc.pending() || now.Before(rc.retryAt):
		case rc.failed:
			retries = append(retries, rc)
		default:
			start(rc)
		}
		if rc.resync && !c.closed {
			rc.resync = false
			resync = append(resync, rc)
		}
	}
	for _, rc := range retries {
		if failing >= maxWrites/2 || !start(rc) {
			break
		}
		failing++
	}
	c.mu.Unlock()
	for _, rc := range resync {
		c.syncUnbound(ctx, rc)
	}
	for _, rc := range due {
		c.writes.Go(func() {
			c.write(ctx, rc)
			<-c.slots
			c.signal()
		})
	}
}

// syncUnbound starts, restarts or stops the ticker of an unbound route with
// counted sessions to match the cached route's activity interval.
func (c *Counters) syncUnbound(ctx context.Context, rc *routeCounter) {
	var interval time.Duration
	if r := c.cachedRoute(ctx, rc.ref); r != nil && r.Spec.ActivityReportInterval != nil {
		interval = cmp.Or(c.opts.IntervalOverride, r.Spec.ActivityReportInterval.Duration)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || rc.bound || rc.active == 0 || rc.interval == interval {
		return
	}
	c.stopTickerLocked(rc)
	if interval > 0 {
		c.startTickerLocked(rc, interval, 0)
	}
}

// increments are what one write adds to a route: the counts pending when it
// started. More can arrive while it runs.
type increments struct {
	heartbeat            *heartbeat
	wake, report, active int64
}

func (c *Counters) write(ctx context.Context, rc *routeCounter) {
	ctx, cancel := context.WithTimeoutCause(ctx, writeTimeout, errWriteTimeout)
	defer cancel()
	c.mu.Lock()
	inc := increments{heartbeat: rc.heartbeat, wake: rc.wake, report: rc.report, active: rc.activeInc}
	c.mu.Unlock()
	wroteReport, err := c.patch(ctx, rc, inc)
	if err != nil {
		c.writeFailed(ctx, rc, inc, err)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	rc.written(inc, wroteReport)
}

// patch adds the increments to the route's status, retrying conflicts, and
// returns the report sequence it wrote. Increments the route does not ask
// for, or whose route is gone, are dropped without an error.
func (c *Counters) patch(ctx context.Context, rc *routeCounter, inc increments) (int64, error) {
	reader := c.opts.Cache
	var err error
	for range maxConflictRetries {
		var r gatewayv1alpha1.MinecraftRoute
		if err = reader.Get(ctx, rc.ref.NamespacedName, &r); err != nil {
			break
		}
		if r.UID != rc.ref.UID {
			// A replacement with the same name must not inherit these counts.
			return 0, nil
		}
		// Recheck after conflicts. A delayed tick cannot attest to a
		// new generation or to a binding lost since the tick.
		c.mu.Lock()
		current := rc.heartbeat == inc.heartbeat
		c.mu.Unlock()
		report := inc.report
		if !current || r.Generation != inc.heartbeat.generation || r.DeletionTimestamp != nil {
			report = 0
		}
		withActivity := r.Spec.ActivityReportInterval != nil && (report > 0 || inc.active > 0)
		if inc.wake == 0 && !withActivity {
			return 0, nil // the route does not ask for these increments
		}
		base := r.DeepCopy()
		r.Status.WakeRequests += inc.wake
		var wroteReport int64
		if withActivity {
			if r.Status.Activity == nil {
				r.Status.Activity = &gatewayv1alpha1.RouteActivity{}
			}
			inc.heartbeat.advance(&r, report)
			r.Status.Activity.ActiveSequence += inc.active
			if report > 0 {
				wroteReport = r.Status.Activity.ReportSequence
			}
		}
		err = c.opts.Client.Status().Patch(ctx, &r, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
		if err == nil {
			return wroteReport, nil
		}
		if !apierrors.IsConflict(err) {
			break
		}
		reader = c.opts.APIReader
	}
	if apierrors.IsNotFound(err) {
		// The route disappeared before the read or the status patch.
		return 0, nil
	}
	return 0, err
}

// writeFailed reports a failed write and schedules its retry.
func (c *Counters) writeFailed(ctx context.Context, rc *routeCounter, inc increments, err error) {
	code := statusCode(err)
	c.mu.Lock()
	repeated := !rc.retryAt.IsZero() && rc.lastCode == code
	c.mu.Unlock()
	// A write the stop cut short is made again, and is no failure of
	// the route.
	if !errors.Is(err, context.Canceled) {
		if !repeated {
			c.opts.Log.Error("writing route counters", "route", rc.ref.String(), "err", err)
		}
		if c.opts.WriteFailures != nil {
			c.opts.WriteFailures.Inc()
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	rc.lastCode = code
	refused := code >= 400 && code < 500 && code != http.StatusRequestTimeout &&
		code != http.StatusConflict && code != http.StatusTooManyRequests
	if c.closed && refused {
		// Retrying a refusal would only hold up the stop.
		rc.written(inc, 0)
		return
	}
	rc.writing = false
	// Only a write left unanswered holds its slot for long; a fast
	// failure is paced by retryAt alone.
	rc.failed = rc.failed || errors.Is(context.Cause(ctx), errWriteTimeout)
	delay := time.Second
	if refused || code >= http.StatusInternalServerError {
		rc.backoff = min(max(2*rc.backoff, time.Second), maxBackoff)
		delay = rc.backoff
	}
	rc.retryAt = time.Now().Add(delay)
}

// Transport errors have no API status and use the short retry delay.
func statusCode(err error) int32 {
	var s apierrors.APIStatus
	if errors.As(err, &s) {
		return s.Status().Code
	}
	return 0
}

// written takes off what a write added or dropped, and ends its retries.
// Called under c.mu.
func (rc *routeCounter) written(inc increments, wroteReport int64) {
	rc.wake -= inc.wake
	inc.heartbeat.report -= inc.report
	rc.activeInc -= inc.active
	if inc.report > 0 && wroteReport > inc.heartbeat.reportBaseline {
		inc.heartbeat.reportBaseline = wroteReport
	}
	rc.writing = false
	rc.failed = false
	rc.retryAt = time.Time{}
	rc.backoff = 0
}
