package overlayrelay

import "sync"

// outboxDepth is how far a single overlay may fall behind before we give up on
// it. Cheers arrive a handful per minute at worst, so a client that cannot
// drain 64 frames is wedged, not busy.
const outboxDepth = 64

// Conn is one live overlay connection.
type Conn struct {
	UserID   int
	DeviceID int
	// TwitchID is the broadcaster's Twitch id, "" when it is not known. It is
	// what PushSubscriptions and PushEphemeral match on, since their callers
	// know the Twitch id rather than the local user id. Set once by
	// AddBroadcaster.
	TwitchID string

	out    chan ServerFrame
	cancel func()

	closeOnce sync.Once
}

// Out is the frame queue the websocket writer drains.
func (c *Conn) Out() <-chan ServerFrame { return c.out }

// Close detaches the connection. Safe to call from either pump and more than
// once.
func (c *Conn) Close() {
	c.closeOnce.Do(func() {
		if c.cancel != nil {
			c.cancel()
		}
	})
}

// Registry tracks which broadcasters currently have an overlay attached.
//
// It is intentionally in-process: with one core-api instance the map IS the
// truth, and reading it is how the dashboard answers "is your overlay running?"
// without a heartbeat table and a TTL to guess at. Running more than one
// instance would need this moved behind Postgres LISTEN/NOTIFY or Redis.
type Registry struct {
	mu sync.RWMutex
	m  map[int]*Conn
}

func NewRegistry() *Registry {
	return &Registry{m: make(map[int]*Conn)}
}

// Add registers a connection for userID, displacing any existing one. One live
// overlay per streamer is the model: a second sign-in -- whether a reconnect
// after an unclean disconnect or a different device -- displaces the previous
// connection, which would otherwise sit there absorbing pushes nothing reads.
// deviceID records which device is attached so the dashboard can report it and
// a revocation can target the right socket.
func (r *Registry) Add(userID, deviceID int, cancel func()) *Conn {
	return r.AddBroadcaster(userID, deviceID, "", cancel)
}

// AddBroadcaster is Add that also records the broadcaster's Twitch id on the
// connection, so PushSubscriptions can reach it. The connect endpoint
// resolves the id before registering, so no subscriptions update can land in
// a window where the connection is attached but not yet addressable.
func (r *Registry) AddBroadcaster(userID, deviceID int, twitchID string, cancel func()) *Conn {
	conn := &Conn{
		UserID:   userID,
		DeviceID: deviceID,
		TwitchID: twitchID,
		out:      make(chan ServerFrame, outboxDepth),
		cancel:   cancel,
	}

	r.mu.Lock()
	previous := r.m[userID]
	r.m[userID] = conn
	r.mu.Unlock()

	if previous != nil {
		previous.Close()
	}
	return conn
}

// Remove detaches conn if it is still the registered one. The identity check
// matters: a displaced connection tears down after its replacement has already
// registered, and must not evict it.
func (r *Registry) Remove(conn *Conn) {
	if conn == nil {
		return
	}
	r.mu.Lock()
	if r.m[conn.UserID] == conn {
		delete(r.m, conn.UserID)
	}
	r.mu.Unlock()
	conn.Close()
}

// Push delivers a frame to userID's overlay if one is attached.
//
// A missing or wedged client is not an error: the event is already committed to
// the log, so the overlay picks it up from its cursor on the next connect. What
// must not happen is this blocking -- it runs on the EventSub ingest path, and
// Twitch expects an acknowledgement within seconds.
func (r *Registry) Push(userID int, frame ServerFrame) {
	r.mu.RLock()
	conn := r.m[userID]
	r.mu.RUnlock()
	if conn == nil {
		return
	}
	deliver(conn, frame)
}

// deliver queues frame on conn without ever blocking.
func deliver(conn *Conn, frame ServerFrame) {
	select {
	case conn.out <- frame:
	default:
		// Backed up past outboxDepth. Drop the connection rather than the
		// frame; the client reconnects and replays from its cursor, which is
		// lossless, and the new ready frame carries the current
		// enabled_subscription_types, whereas skipping a frame here would not be.
		conn.Close()
	}
}

// PushSubscriptions sends a MsgSubscriptions frame with types to every
// attached overlay whose broadcaster is twitchID. It has the signature
// EnabledSubscriptions.OnChange expects and is wired to it in
// routes.RegisterRoutes.
//
// Like Push it never blocks (it may run under the tracker's lock and on the
// EventSub webhook path) and starts no goroutine: a wedged client is
// disconnected rather than waited on, and on reconnect its ready frame
// carries the current set. No overlay attached for twitchID, or an empty
// twitchID, is a no-op.
func (r *Registry) PushSubscriptions(twitchID string, types []string) {
	targets := r.attachedTo(twitchID)
	if len(targets) == 0 {
		return
	}
	frame := SubscriptionsFrame(types)
	for _, conn := range targets {
		deliver(conn, frame)
	}
}

// PushEphemeral hands frame to the overlay currently connected for a
// broadcaster (Twitch id) and reports whether one took it. The frame is
// live-only: it must carry no seq, it is never stored, and no overlay
// connected means it is dropped for good.
//
// It never blocks. Unlike Push, a full outbox drops the frame and keeps the
// connection: reconnecting could not bring the frame back, and a burst of chat
// commands must not cut the socket that paid events arrive on.
func (r *Registry) PushEphemeral(broadcasterTwitchID string, frame ServerFrame) bool {
	delivered := false
	for _, conn := range r.attachedTo(broadcasterTwitchID) {
		select {
		case conn.out <- frame:
			delivered = true
		default:
		}
	}
	return delivered
}

// attachedTo returns the connections whose broadcaster is twitchID, none when
// it is "" (a connection whose Twitch id is unknown also has "").
func (r *Registry) attachedTo(twitchID string) []*Conn {
	if r == nil || twitchID == "" {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	var targets []*Conn
	for _, conn := range r.m {
		if conn.TwitchID == twitchID {
			targets = append(targets, conn)
		}
	}
	return targets
}

// IsConnected reports whether userID has an overlay attached.
func (r *Registry) IsConnected(userID int) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.m[userID]
	return ok
}

// ConnectedDeviceID returns the device id of userID's attached overlay, if any.
// The dashboard uses it to mark which of a streamer's registered devices is
// currently live.
func (r *Registry) ConnectedDeviceID(userID int) (int, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	conn, ok := r.m[userID]
	if !ok {
		return 0, false
	}
	return conn.DeviceID, true
}

// DisconnectDevice tears down userID's live connection only if it is the given
// device. Revocation calls this so a revoked token's open socket stops
// immediately, rather than lingering until it next reconnects -- but a
// different, still-valid device of the same user keeps its connection.
func (r *Registry) DisconnectDevice(userID, deviceID int) {
	r.mu.RLock()
	conn, ok := r.m[userID]
	r.mu.RUnlock()
	if ok && conn.DeviceID == deviceID {
		conn.Close()
	}
}

// Count is the number of attached overlays, for logging and health output.
func (r *Registry) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.m)
}
