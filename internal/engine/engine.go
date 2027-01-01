// Package engine is the core of sync. It sends what the user copies to the
// group and puts what arrives on the clipboard.
//
// Clips are ordered by a hybrid logical clock: the time, but always later than
// any clip the device has seen. Ties are broken by device ID. The latest wins
// on every device, so all clipboards converge whatever order messages arrive
// in.
package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/meetmehta0685/Clipboard-Sync/internal/clipboard"
	"github.com/meetmehta0685/Clipboard-Sync/internal/config"
	"github.com/meetmehta0685/Clipboard-Sync/internal/crypto"
	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
	"github.com/meetmehta0685/Clipboard-Sync/internal/store"
	"github.com/meetmehta0685/Clipboard-Sync/internal/transport"
)

const (
	// maxOutbox is how many sent clips are kept for resending.
	maxOutbox = 16
	// giveUpAfter is how long an incomplete clip may go without a new chunk.
	// Chunks queue behind those of earlier clips, so it can take a while.
	giveUpAfter = 10 * time.Minute
)

// Connect creates the transports for a group.
type Connect func(crypto.GroupKey) []transport.Transport

// Engine syncs one device.
type Engine struct {
	state   *config.State
	history *store.Store
	connect Connect
	log     *slog.Logger

	pollEvery  time.Duration // how often to check the clipboard
	stallAfter time.Duration // when to ask for missing chunks

	regroup chan struct{}

	mu         sync.Mutex // guards everything below, clipboard access included
	watcher    watcher
	paused     bool
	skipped    int
	key        crypto.GroupKey
	transports []transport.Transport
	clock      int64 // latest clip time seen
	latest     stamp // of the clip last on the clipboard
	partials   map[string]*partial
	outbox     []*outgoing
	// unannounced is set until the relay has our latest device list.
	unannounced bool
	// The last relay message handled, saved once all clips are complete.
	relayGen string
	relaySeq uint64
	subs     map[chan Event]bool
}

// stamp orders clips.
type stamp struct {
	clock  int64
	origin string
}

func (s stamp) after(o stamp) bool {
	if s.clock != o.clock {
		return s.clock > o.clock
	}
	return s.origin > o.origin
}

// partial is a clip that is still missing chunks.
type partial struct {
	clip    *protocol.Clip
	chunks  [][]byte  // nil where missing
	arrived time.Time // the last chunk
	asked   time.Time // for the missing ones
}

func (p *partial) missing() (indexes []int) {
	for i, c := range p.chunks {
		if c == nil {
			indexes = append(indexes, i)
		}
	}
	return indexes
}

// outgoing is a clip this device sent.
type outgoing struct {
	clip  protocol.Clip // without its payload
	data  []byte
	acked bool // the relay has it
}

// New creates an engine for a profile. Run starts it.
func New(state *config.State, cb clipboard.Clipboard, history *store.Store, connect Connect, log *slog.Logger) *Engine {
	group := state.Group()
	return &Engine{
		state:      state,
		history:    history,
		connect:    connect,
		log:        log,
		pollEvery:  300 * time.Millisecond,
		stallAfter: 2 * time.Second,
		regroup:    make(chan struct{}, 1),
		watcher:    watcher{cb: cb, count: -1},
		key:        group.Key,
		clock:      group.Clock,
		latest:     stamp{clock: group.Clock},
		partials:   map[string]*partial{},
		subs:       map[chan Event]bool{},
	}
}

// Run syncs until ctx ends.
func (e *Engine) Run(ctx context.Context) {
	e.mu.Lock()
	// What is on the clipboard already isn't news.
	if _, _, err := e.watcher.poll(); err != nil {
		e.log.Warn("cannot read the clipboard", "err", err)
	}
	e.housekeep()
	e.mu.Unlock()

	var connections sync.WaitGroup
	connections.Go(func() { e.runTransports(ctx) })
	defer connections.Wait()

	poll := time.NewTicker(e.pollEvery)
	defer poll.Stop()
	sweep := time.NewTicker(e.stallAfter / 2)
	defer sweep.Stop()
	hourly := time.NewTicker(time.Hour)
	defer hourly.Stop()
	for {
		var step func()
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
			step = func() { e.sendCopied() }
		case <-sweep.C:
			step = e.requestMissing
		case <-hourly.C:
			step = e.housekeep
		}
		e.mu.Lock()
		step()
		e.mu.Unlock()
	}
}

// runTransports runs the group's transports, replacing them whenever Regroup
// is called.
func (e *Engine) runTransports(ctx context.Context) {
	for ctx.Err() == nil {
		e.mu.Lock()
		key := e.key
		transports := e.connect(key)
		e.transports = transports
		e.mu.Unlock()

		session, cancel := context.WithCancel(ctx)
		inbox := make(chan transport.Incoming, 64)
		var running sync.WaitGroup
		running.Go(func() { e.handleAll(session, key, inbox) })
		for _, t := range transports {
			running.Go(func() {
				if err := t.Run(session, inbox); session.Err() == nil {
					e.log.Error("transport stopped", "transport", t.Name(), "err", err)
				}
			})
		}
		select {
		case <-ctx.Done():
		case <-e.regroup:
		}
		cancel()
		running.Wait()
	}
}

// handleAll handles the messages of a group until ctx ends.
func (e *Engine) handleAll(ctx context.Context, key crypto.GroupKey, inbox <-chan transport.Incoming) {
	for {
		select {
		case <-ctx.Done():
			return
		case in := <-inbox:
			e.mu.Lock()
			// An old group's relay acknowledging a clip says nothing about
			// the new one.
			if bytes.Equal(key, e.key) {
				e.handle(in)
			}
			e.mu.Unlock()
		}
	}
}

// Regroup reconnects after the group key or the connection settings changed.
func (e *Engine) Regroup() {
	select {
	case e.regroup <- struct{}{}:
	default: // already pending
	}
}

// SwitchGroup calls change, which makes this device join or leave a group, and
// starts afresh in the new one.
func (e *Engine) SwitchGroup(change func() error) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := change(); err != nil {
		return err
	}
	e.outbox = nil // not for the new group
	e.groupChanged()
	e.latest = stamp{clock: e.clock}
	return nil
}

// groupChanged moves the engine to the group in its state.
func (e *Engine) groupChanged() {
	g := e.state.Group()
	e.key, e.clock = g.Key, g.Clock
	e.transports = nil
	clear(e.partials) // the rest won't come
	for _, out := range e.outbox {
		out.acked = false // nobody has it under the new key
	}
	e.Regroup()
}

func (e *Engine) broadcast(m *protocol.Message) {
	for _, t := range e.transports {
		t.Send(m)
	}
}

// Send sends a clip to the other devices. It doesn't touch the local clipboard.
func (e *Engine) Send(typ string, data []byte) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.send(typ, data)
}

func (e *Engine) send(typ string, data []byte) error {
	if len(data) == 0 {
		return errors.New("nothing to send")
	}
	if len(data) > protocol.MaxClipSize {
		return fmt.Errorf("%d bytes is over the limit of %d", len(data), protocol.MaxClipSize)
	}
	clip := protocol.Clip{
		ID:     rand.Text(),
		Origin: e.state.DeviceID(),
		// Time makes this clip beat older ones that we haven't received yet.
		Clock: max(e.clock+1, time.Now().UnixMilli()),
		Type:  typ,
		Size:  int64(len(data)),
		Sent:  time.Now().UnixMilli(),
	}
	e.advance(clip.Clock)
	if typ != protocol.File {
		e.latest = stamp{clip.Clock, clip.Origin}
	}
	out := &outgoing{clip: clip, data: data}
	e.outbox = append(e.outbox, out)
	if len(e.outbox) > maxOutbox {
		e.outbox = slices.Delete(e.outbox, 0, 1)
	}
	e.record("sent", &clip, data)
	e.broadcast(e.sealHeader(out))
	return nil
}

// sealHeader encrypts the message that announces a clip. It has the first
// chunk, which for most clips is all there is.
func (e *Engine) sealHeader(out *outgoing) *protocol.Message {
	clip := out.clip
	clip.Payload = e.sealChunk(out, 0)
	return &protocol.Message{Clip: &clip}
}

func (e *Engine) sealChunk(out *outgoing, index int) []byte {
	start := index * protocol.ChunkSize
	end := min(start+protocol.ChunkSize, len(out.data))
	return e.key.SealChunk(&out.clip, index, out.data[start:end])
}

func (e *Engine) advance(clock int64) {
	if clock <= e.clock {
		return
	}
	e.clock = clock
	if err := e.state.SetClock(clock); err != nil {
		e.log.Error("cannot save the clock", "err", err)
	}
}

// sendCopied sends what the user copied since the last check, and reports
// whether there was anything.
func (e *Engine) sendCopied() bool {
	c, ok, err := e.watcher.poll()
	if err != nil {
		e.log.Debug("cannot read the clipboard", "err", err)
	}
	if !ok {
		return false
	}
	if e.paused {
		e.watcher.skipped()
		return false
	}
	if reason := blocked(c, e.state.Settings()); reason != "" {
		e.watcher.skipped()
		e.skipped++
		e.log.Info("not syncing clip", "reason", reason)
		return false
	}
	if err := e.send(c.Type, c.Data); err != nil {
		e.log.Error("cannot send clip", "err", err)
		return false
	}
	return true
}

func (e *Engine) handle(in transport.Incoming) {
	m := in.Msg
	if m.Gen != "" && m.Gen != e.relayGen {
		e.unannounced = true // that relay may not have our device list
	}
	switch {
	case m.Ready:
		e.catchUp(in.Reply)
	case m.Ack == protocol.RosterAck:
		e.unannounced = false
	case m.Ack != "":
		if out := e.sent(m.Ack); out != nil {
			out.acked = true
		}
	case m.Clip != nil:
		e.handleClip(m.Clip, in)
	case m.Chunk != nil:
		e.handleChunk(m.Chunk, in.Via)
	case m.Need != nil:
		if out := e.sent(m.Need.ID); out != nil {
			for _, i := range m.Need.Indexes {
				if i > 0 && i < out.clip.Chunks() {
					in.Reply(&protocol.Message{Chunk: &protocol.Chunk{ID: m.Need.ID, Index: i, Payload: e.sealChunk(out, i)}})
				}
			}
		}
	case m.Roster != nil:
		e.handleRoster(m.Roster)
	case m.Rekey != nil:
		e.handleRekey(m.Rekey)
	}
	if m.Gen != "" {
		e.relayGen, e.relaySeq = m.Gen, m.Seq
	}
	// After a restart, the relay must repeat the clips that weren't complete.
	if e.relayGen != "" && len(e.partials) == 0 {
		if err := e.state.SetRelayCursor(e.relayGen, e.relaySeq); err != nil {
			e.log.Error("cannot save the relay cursor", "err", err)
		}
	}
}

func (e *Engine) sent(id string) *outgoing {
	i := slices.IndexFunc(e.outbox, func(o *outgoing) bool { return o.clip.ID == id })
	if i < 0 {
		return nil
	}
	return e.outbox[i]
}

// catchUp sends the relay what it hasn't acknowledged: whatever changed while it
// was unreachable, or got lost with the previous connection.
func (e *Engine) catchUp(reply func(*protocol.Message)) {
	if e.unannounced {
		reply(e.sealRoster())
	}
	for _, out := range e.outbox {
		if !out.acked {
			reply(e.sealHeader(out))
		}
	}
}

func (e *Engine) handleClip(c *protocol.Clip, in transport.Incoming) {
	if e.partials[c.ID] != nil || c.Size <= 0 || c.Size > protocol.MaxClipSize {
		return
	}
	first, err := e.key.OpenChunk(c, 0, c.Payload)
	if err != nil {
		e.log.Warn("ignoring clip", "id", c.ID, "via", in.Via, "err", err)
		return
	}
	// Only now is the header known to be genuine.
	e.advance(c.Clock)
	if c.Origin == e.state.DeviceID() || e.history.Has(c.ID) {
		return
	}
	p := &partial{clip: c, chunks: make([][]byte, c.Chunks()), arrived: time.Now()}
	p.chunks[0] = first
	e.partials[c.ID] = p
	if missing := p.missing(); missing != nil {
		in.Reply(&protocol.Message{Need: &protocol.Need{ID: c.ID, Indexes: missing}})
		return
	}
	e.finish(p, in.Via)
}

func (e *Engine) handleChunk(c *protocol.Chunk, via string) {
	p := e.partials[c.ID]
	if p == nil || c.Index < 0 || c.Index >= len(p.chunks) || p.chunks[c.Index] != nil {
		return
	}
	data, err := e.key.OpenChunk(p.clip, c.Index, c.Payload)
	if err != nil {
		e.log.Warn("ignoring chunk", "id", c.ID, "index", c.Index, "via", via, "err", err)
		return
	}
	p.chunks[c.Index] = data
	p.arrived = time.Now()
	if p.missing() == nil {
		e.finish(p, via)
	}
}

// finish delivers a complete clip.
func (e *Engine) finish(p *partial, via string) {
	clip := p.clip
	delete(e.partials, clip.ID)
	data := bytes.Join(p.chunks, nil)
	if int64(len(data)) != clip.Size {
		e.log.Warn("ignoring clip of the wrong size", "id", clip.ID, "want", clip.Size, "got", len(data))
		return
	}
	e.log.Info("received clip", "id", clip.ID, "type", clip.Type, "size", clip.Size, "via", via)
	e.record("received", clip, data)

	if clip.Type == protocol.File { // doesn't go on the clipboard
		if err := e.saveFile(data); err != nil {
			e.log.Error("cannot save file", "err", err)
		}
		return
	}
	s := stamp{clip.Clock, clip.Origin}
	if !s.after(e.latest) {
		return
	}
	e.latest = s
	if clip.Type == protocol.Image && !e.state.Settings().SyncImages {
		return
	}
	// If the user copied something in the meantime, that is newer.
	if e.sendCopied() {
		return
	}
	if err := e.watcher.write(clipboard.Content{Type: clip.Type, Data: data}); err != nil {
		e.log.Error("cannot write the clipboard", "err", err)
	}
}

// requestMissing asks for the chunks of clips that stopped arriving.
func (e *Engine) requestMissing() {
	if !slices.ContainsFunc(e.transports, transport.Transport.Connected) {
		for _, p := range e.partials {
			p.arrived = time.Now() // nobody to ask, so don't give up
		}
		return
	}
	for id, p := range e.partials {
		switch {
		case time.Since(p.arrived) > giveUpAfter:
			e.log.Warn("giving up on incomplete clip", "id", id)
			delete(e.partials, id)
			continue
		case time.Since(p.arrived) < e.stallAfter, time.Since(p.asked) < e.stallAfter:
			continue
		}
		p.asked = time.Now()
		e.broadcast(&protocol.Message{Need: &protocol.Need{ID: id, Indexes: p.missing()}})
	}
}

// AnnounceDevices sends the group this device's list of its members.
func (e *Engine) AnnounceDevices() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.unannounced = true
	e.broadcast(e.sealRoster())
	e.emit("info", "device list changed")
}

func (e *Engine) sealRoster() *protocol.Message {
	roster, _ := json.Marshal(e.state.Group().Devices)
	return &protocol.Message{Roster: e.key.SealRoster(roster)}
}

func (e *Engine) handleRoster(box []byte) {
	roster, err := e.key.OpenRoster(box)
	if err != nil {
		e.log.Warn("ignoring device list", "err", err)
		return
	}
	var devices []config.Device
	if err := json.Unmarshal(roster, &devices); err != nil {
		e.log.Warn("ignoring device list", "err", err)
		return
	}
	changed, err := e.state.AddDevices(devices...)
	if err != nil {
		e.log.Error("cannot save the device list", "err", err)
	}
	if changed {
		e.emit("info", "device list changed")
	}
}

// rekeyContext ties a new group key to the one it replaces, so the relay can't
// replay it later to bring back a key that a since removed device knows.
func rekeyContext(old crypto.GroupKey) string { return "clipsync rekey " + old.Room() }

// RemoveDevice moves everyone but the given device to a new group key, so it
// can't read anything sent from now on. deliver must get the messages it is
// given to the relay, which keeps them for devices that are offline.
func (e *Engine) RemoveDevice(id string, deliver func([]*protocol.Message) error) error {
	g := e.state.Group()
	if id == e.state.DeviceID() {
		return errors.New("cannot remove this device; use leave instead")
	}
	keep := slices.DeleteFunc(slices.Clone(g.Devices), func(d config.Device) bool { return d.ID == id })
	if len(keep) == len(g.Devices) {
		return fmt.Errorf("no device with ID %q", id)
	}
	next := config.Group{Key: crypto.NewGroupKey(), Clock: g.Clock, Devices: keep}
	payload, _ := json.Marshal(next)
	var msgs []*protocol.Message
	for _, d := range keep {
		if d.ID == e.state.DeviceID() {
			continue
		}
		box, err := crypto.SealTo(e.state.Identity, d.Pub, payload, rekeyContext(g.Key))
		if err != nil {
			return fmt.Errorf("encrypt the new key for %s: %w", d.Name, err)
		}
		msgs = append(msgs, &protocol.Message{Rekey: box})
	}
	if err := deliver(msgs); err != nil {
		return err
	}
	e.mu.Lock()
	for _, m := range msgs {
		e.broadcast(m)
	}
	e.mu.Unlock()
	time.Sleep(300 * time.Millisecond) // let LAN peers get it before we hang up
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.changeKey(next)
}

func (e *Engine) changeKey(g config.Group) error {
	g.Clock = max(g.Clock, e.clock)
	if err := e.state.JoinGroup(g); err != nil {
		return err
	}
	e.log.Info("group key changed")
	e.groupChanged()
	return nil
}

func (e *Engine) handleRekey(box []byte) {
	sender, payload, err := crypto.OpenFrom(e.state.Identity, box, rekeyContext(e.key))
	if err != nil {
		return // for another device
	}
	if !slices.ContainsFunc(e.state.Group().Devices, func(d config.Device) bool { return bytes.Equal(d.Pub, sender) }) {
		return
	}
	var next config.Group
	if err := json.Unmarshal(payload, &next); err != nil {
		e.log.Warn("ignoring new group key", "err", err)
		return
	}
	if err := e.changeKey(next); err != nil {
		e.log.Error("cannot save the new group key", "err", err)
	}
}

func (e *Engine) record(event string, c *protocol.Clip, data []byte) {
	clip := store.Clip{ID: c.ID, Origin: c.Origin, Type: c.Type, Created: time.UnixMilli(c.Sent), Data: data}
	if err := e.history.Add(clip); err != nil {
		e.log.Error("cannot save clip to history", "err", err)
	}
	e.emit(event, clip.Preview(200))
}

func (e *Engine) housekeep() {
	s := e.state.Settings()
	var cutoff time.Time
	if s.HistoryDays > 0 {
		cutoff = time.Now().AddDate(0, 0, -int(s.HistoryDays))
	}
	if err := e.history.Prune(s.HistoryLimit, cutoff); err != nil {
		e.log.Error("cannot prune history", "err", err)
	}
}

// ClearHistory deletes the history on this device.
func (e *Engine) ClearHistory() error {
	if err := e.history.Clear(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.emit("info", "history cleared") // or the tray would go on showing it
	return nil
}

// Copy puts a clip from history back on the clipboard, or saves it again if it
// is a file. id may be a prefix.
func (e *Engine) Copy(id string) error {
	c, err := e.history.Get(id)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if c.Type == protocol.File {
		return e.saveFile(c.Data)
	}
	e.sendCopied() // or it would be lost
	return e.watcher.write(clipboard.Content{Type: c.Type, Data: c.Data})
}

// Pause stops or resumes sending what the user copies.
func (e *Engine) Pause(paused bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.paused = paused
}

// Event is something worth showing the user.
type Event struct {
	Type string `json:"type"` // "sent", "received" or "info"
	Text string `json:"text"`
}

// Subscribe returns a channel of events, and a function to stop them. Events
// are dropped if nobody is reading.
func (e *Engine) Subscribe() (events <-chan Event, cancel func()) {
	ch := make(chan Event, 32)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.subs[ch] = true
	return ch, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		delete(e.subs, ch)
	}
}

func (e *Engine) emit(typ, text string) {
	for ch := range e.subs {
		select {
		case ch <- Event{typ, text}:
		default:
		}
	}
}

// Status is a snapshot of the engine.
type Status struct {
	Paused     bool            `json:"paused"`
	Skipped    int             `json:"skipped"`    // clips the filter kept back
	Transports map[string]bool `json:"transports"` // whether each is connected
}

// Status returns the current status.
func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := Status{Paused: e.paused, Skipped: e.skipped, Transports: map[string]bool{}}
	for _, t := range e.transports {
		s.Transports[t.Name()] = t.Connected()
	}
	return s
}
