package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	mathrand "math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/meetmehta0685/Clipboard-Sync/internal/clipboard"
	"github.com/meetmehta0685/Clipboard-Sync/internal/config"
	"github.com/meetmehta0685/Clipboard-Sync/internal/crypto"
	"github.com/meetmehta0685/Clipboard-Sync/internal/keystore"
	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
	"github.com/meetmehta0685/Clipboard-Sync/internal/store"
	"github.com/meetmehta0685/Clipboard-Sync/internal/transport"
)

// memory is a clipboard in memory.
type memory struct {
	mu      sync.Mutex
	content clipboard.Content
	count   int64
	writes  int // by the engine
	err     error
}

func (m *memory) Read() (clipboard.Content, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.content, m.err
}

func (m *memory) set(c clipboard.Content) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.content = c
	m.count++
}

func (m *memory) Write(c clipboard.Content) error {
	m.set(c)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writes++
	return nil
}

func (m *memory) ChangeCount() (int64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.count, true
}

func (m *memory) copyText(s string) { m.set(text(s)) }

func (m *memory) text() string {
	c, _ := m.Read()
	return string(c.Data)
}

func text(s string) clipboard.Content {
	return clipboard.Content{Type: protocol.Text, Data: []byte(s)}
}

// network connects the engines in the same room.
type network struct {
	name     string
	maxDelay time.Duration // reorders messages
	loss     float64       // of chunks

	mu    sync.Mutex
	nodes map[*node]bool
}

func newNetwork(name string) *network { return &network{name: name, nodes: map[*node]bool{}} }

type node struct {
	net   *network
	room  string
	queue *transport.Queue
}

func (n *node) Name() string    { return n.net.name }
func (n *node) Connected() bool { return true }

func (n *node) Run(ctx context.Context, inbox chan<- transport.Incoming) error {
	n.net.mu.Lock()
	n.net.nodes[n] = true
	n.net.mu.Unlock()
	defer func() {
		n.net.mu.Lock()
		delete(n.net.nodes, n)
		n.net.mu.Unlock()
	}()
	for m := n.queue.Next(ctx); m != nil; m = n.queue.Next(ctx) {
		select {
		case inbox <- transport.Incoming{Msg: m, Via: n.Name(), Reply: n.Send}:
		case <-ctx.Done():
		}
	}
	return ctx.Err()
}

func (n *node) Send(m *protocol.Message) {
	n.net.mu.Lock()
	defer n.net.mu.Unlock()
	for peer := range n.net.nodes {
		if peer == n || peer.room != n.room || (m.Chunk != nil && mathrand.Float64() < n.net.loss) {
			continue
		}
		received, err := protocol.Decode(protocol.Encode(m))
		if err != nil {
			panic(err)
		}
		if n.net.maxDelay == 0 {
			peer.queue.Push(received)
		} else {
			time.AfterFunc(mathrand.N(n.net.maxDelay), func() { peer.queue.Push(received) })
		}
	}
}

type device struct {
	*Engine
	cb *memory
}

// newGroup creates paired devices that aren't running yet.
func newGroup(t *testing.T, names []string, nets ...*network) (devices []device) {
	t.Helper()
	group := config.Group{Key: crypto.NewGroupKey()}
	for _, name := range names {
		dir := t.TempDir()
		state, err := config.Load(dir, keystore.File(filepath.Join(dir, "secrets.json")))
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(state.Set("name", name), state.Set("download_dir", filepath.Join(dir, "downloads"))); err != nil {
			t.Fatal(err)
		}
		self, _ := state.Device(state.DeviceID())
		group.Devices = append(group.Devices, self)
		devices = append(devices, newDevice(t, state, nets...))
	}
	for _, d := range devices {
		if err := d.SwitchGroup(func() error { return d.state.JoinGroup(group) }); err != nil {
			t.Fatal(err)
		}
	}
	return devices
}

func newDevice(t *testing.T, state *config.State, nets ...*network) device {
	t.Helper()
	history, err := store.Open(filepath.Join(state.Dir, "clips.db"), make([]byte, crypto.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { history.Close() })
	connect := func(key crypto.GroupKey) (ts []transport.Transport) {
		for _, n := range nets {
			ts = append(ts, &node{n, key.Room(), transport.NewQueue()})
		}
		return ts
	}
	d := device{cb: &memory{}}
	d.Engine = New(state, d.cb, history, connect, slog.New(slog.DiscardHandler))
	d.pollEvery = 5 * time.Millisecond
	d.stallAfter = 100 * time.Millisecond
	return d
}

// run starts devices and waits until they are connected to every network.
func run(t *testing.T, devices []device, nets ...*network) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	for _, d := range devices {
		running.Go(func() { d.Run(ctx) })
	}
	t.Cleanup(func() { cancel(); running.Wait() })
	eventually(t, "connections", func() bool {
		for _, n := range nets {
			n.mu.Lock()
			connected := len(n.nodes)
			n.mu.Unlock()
			if connected < len(devices) {
				return false
			}
		}
		return true
	})
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for", what)
		}
	}
}

func (d device) clips(t *testing.T) []store.Clip {
	t.Helper()
	clips, err := d.history.List(1000, "")
	if err != nil {
		t.Fatal(err)
	}
	return clips
}

func everyoneHas(devices []device, want string) func() bool {
	return func() bool {
		return !slices.ContainsFunc(devices, func(d device) bool { return d.cb.text() != want })
	}
}

// sealAll encrypts all of a clip.
func (d device) sealAll(clip protocol.Clip, data []byte) []*protocol.Message {
	out := &outgoing{clip: clip, data: data}
	msgs := []*protocol.Message{d.sealHeader(out)}
	for i := 1; i < clip.Chunks(); i++ {
		msgs = append(msgs, &protocol.Message{Chunk: &protocol.Chunk{ID: clip.ID, Index: i, Payload: d.sealChunk(out, i)}})
	}
	return msgs
}

// receive hands a device the messages another one would send for a clip.
func (d device) receive(from device, typ string, clock int64, data []byte) {
	clip := protocol.Clip{ID: rand.Text(), Origin: from.state.DeviceID(), Clock: clock, Type: typ, Size: int64(len(data)), Sent: 1}
	d.receiveAll(from.sealAll(clip, data))
}

func (d device) receiveAll(msgs []*protocol.Message) {
	for _, m := range msgs {
		d.handle(transport.Incoming{Msg: m, Reply: func(*protocol.Message) {}})
	}
}

func TestSyncOverTwoNetworks(t *testing.T) {
	lan, relay := newNetwork("lan"), newNetwork("relay")
	relay.maxDelay = 20 * time.Millisecond
	devices := newGroup(t, []string{"a", "b", "c"}, lan, relay)
	devices[0].cb.copyText("from before the start")
	run(t, devices, lan, relay)

	devices[0].cb.copyText("hello from a")
	eventually(t, "a's clip", everyoneHas(devices, "hello from a"))
	devices[1].cb.copyText("reply from b")
	eventually(t, "b's clip", everyoneHas(devices, "reply from b"))

	time.Sleep(100 * time.Millisecond) // for duplicates and echoes
	for i, d := range devices {
		if n := len(d.clips(t)); n != 2 {
			t.Errorf("device %d has %d clips in its history, want 2", i, n)
		}
	}
	if n := devices[2].cb.writes; n != 2 {
		t.Errorf("c's clipboard was written %d times, want 2", n)
	}
}

func TestConcurrentCopiesConverge(t *testing.T) {
	for i := range 5 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			net := newNetwork("net")
			net.maxDelay = 40 * time.Millisecond
			devices := newGroup(t, []string{"a", "b", "c"}, net)
			run(t, devices, net)
			for i, d := range devices {
				d.cb.copyText(fmt.Sprint("copy ", i))
			}
			eventually(t, "everyone to have everything", func() bool {
				return !slices.ContainsFunc(devices, func(d device) bool { return len(d.clips(t)) != 3 })
			})
			eventually(t, "the clipboards to converge", func() bool { return everyoneHas(devices, devices[0].cb.text())() })
		})
	}
}

func TestImageSurvivesChunkLoss(t *testing.T) {
	net := newNetwork("net")
	net.loss = 0.3
	devices := newGroup(t, []string{"a", "b"}, net)
	run(t, devices, net)
	image := make([]byte, 20*protocol.ChunkSize+1)
	_, _ = rand.Read(image)
	if err := devices[0].Send(protocol.Image, image); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the image", func() bool {
		c, _ := devices[1].cb.Read()
		return c.Type == protocol.Image && bytes.Equal(c.Data, image)
	})
}

func TestRemoveDevice(t *testing.T) {
	net := newNetwork("net")
	devices := newGroup(t, []string{"a", "b", "c"}, net)
	run(t, devices, net)
	a, b, c := devices[0], devices[1], devices[2]

	offline := errors.New("offline")
	if err := a.RemoveDevice(c.state.DeviceID(), func([]*protocol.Message) error { return offline }); !errors.Is(err, offline) || a.state.Group().Key.Room() != c.state.Group().Key.Room() {
		t.Fatalf("switched keys without telling anyone: %v", err)
	}
	if err := a.RemoveDevice(a.state.DeviceID(), nil); err == nil {
		t.Fatal("removed itself")
	}
	if err := a.RemoveDevice(c.state.DeviceID(), func(msgs []*protocol.Message) error {
		if len(msgs) != 1 {
			t.Errorf("%d devices get the new key, want 1", len(msgs))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	inNewRoom := func(d device) bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.key.Room() == a.state.Group().Key.Room()
	}
	eventually(t, "a and b to change keys", func() bool { return inNewRoom(a) && inNewRoom(b) })
	if g := b.state.Group(); len(g.Devices) != 2 {
		t.Errorf("b's group: %+v", g)
	}
	if c.state.Group().Key.Room() == a.state.Group().Key.Room() {
		t.Error("c got the new key")
	}
	eventually(t, "b to get a clip under the new key", func() bool {
		_ = a.Send(protocol.Text, []byte("without c"))
		return b.cb.text() == "without c"
	})
	if c.cb.text() != "" {
		t.Error("c read a clip from after its removal")
	}
}

func TestRekeyIsCheckedAgainstTheGroup(t *testing.T) {
	devices := newGroup(t, []string{"a", "b"})
	a, b := devices[0], devices[1]
	first := b.state.Group().Key
	next := config.Group{Key: crypto.NewGroupKey(), Clock: 7, Devices: b.state.Group().Devices}
	rekey := func(sender device, old crypto.GroupKey) *protocol.Message {
		payload, _ := json.Marshal(next)
		box, err := crypto.SealTo(sender.state.Identity, b.state.Identity.PublicKey().Bytes(), payload, rekeyContext(old))
		if err != nil {
			t.Fatal(err)
		}
		return &protocol.Message{Rekey: box}
	}
	genuine := rekey(a, first)
	b.receiveAll([]*protocol.Message{rekey(newGroup(t, []string{"stranger"})[0], first), rekey(a, next.Key)})
	if !bytes.Equal(b.key, first) {
		t.Fatal("accepted a key from a stranger or for another group")
	}
	b.receiveAll([]*protocol.Message{genuine})
	if !bytes.Equal(b.key, next.Key) || b.clock != 7 {
		t.Fatal("rejected a genuine key")
	}
	// The relay repeats it once b is in another group with a.
	if err := b.SwitchGroup(b.state.LeaveGroup); err != nil {
		t.Fatal(err)
	}
	if _, err := b.state.AddDevices(next.Devices...); err != nil {
		t.Fatal(err)
	}
	b.receiveAll([]*protocol.Message{genuine})
	if bytes.Equal(b.key, next.Key) {
		t.Fatal("went back to an old key")
	}
}

// script is a transport that receives the given messages.
type script []*protocol.Message

func (s script) Name() string           { return "script" }
func (s script) Connected() bool        { return true }
func (s script) Send(*protocol.Message) {}

func (s script) Run(ctx context.Context, inbox chan<- transport.Incoming) error {
	for _, m := range s {
		select {
		case inbox <- transport.Incoming{Msg: m, Reply: s.Send}:
		case <-ctx.Done():
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

func TestLateAckFromTheOldGroupIsIgnored(t *testing.T) {
	devices := newGroup(t, []string{"a", "b"})
	a, b := devices[0], devices[1]
	if err := b.Send(protocol.Text, []byte("copied during the rekey")); err != nil {
		t.Fatal(err)
	}
	next, _ := json.Marshal(config.Group{Key: crypto.NewGroupKey(), Devices: b.state.Group().Devices})
	box, err := crypto.SealTo(a.state.Identity, b.state.Identity.PublicKey().Bytes(), next, rekeyContext(b.key))
	if err != nil {
		t.Fatal(err)
	}
	old := b.key
	moved := make(chan bool)
	reconnected := sync.OnceFunc(func() { close(moved) })
	b.connect = func(key crypto.GroupKey) []transport.Transport {
		if !bytes.Equal(key, old) {
			reconnected()
			return nil
		}
		return []transport.Transport{script{{Rekey: box}, {Ack: b.outbox[0].clip.ID}}}
	}
	run(t, devices[1:])
	<-moved
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.outbox[0].acked {
		t.Error("the new group won't get the clip")
	}
}

func TestSwitchGroupAdoptsItsClock(t *testing.T) {
	devices := newGroup(t, []string{"a", "b"})
	a, b := devices[0], devices[1]
	if err := b.Send(protocol.Text, []byte("solo")); err != nil { // b used to be alone
		t.Fatal(err)
	}
	if err := b.SwitchGroup(func() error { return b.state.JoinGroup(a.state.Group()) }); err != nil {
		t.Fatal(err)
	}
	b.receive(a, protocol.Text, 1, []byte("first in the group"))
	if b.cb.text() != "first in the group" || len(b.outbox) != 0 {
		t.Fatalf("clipboard %q, %d clips to send", b.cb.text(), len(b.outbox))
	}
}

func TestRoster(t *testing.T) {
	devices := newGroup(t, []string{"a", "b"})
	a, b := devices[0], devices[1]
	net := newNetwork("net")
	peer := &node{net, "", transport.NewQueue()}
	net.nodes[peer] = true
	a.transports = []transport.Transport{&node{net, "", nil}}
	if _, err := a.state.AddDevices(config.Device{ID: "new", Name: "phone", Added: time.Now()}); err != nil {
		t.Fatal(err)
	}
	a.AnnounceDevices()
	b.receiveAll([]*protocol.Message{peer.queue.Next(t.Context())})
	if d, ok := b.state.Device("new"); !ok || d.Name != "phone" {
		t.Fatal("b didn't learn about the new device")
	}
}

func TestCatchesUpWithTheRelay(t *testing.T) {
	d := newGroup(t, []string{"a"})[0]
	var replies []*protocol.Message
	handle := func(m protocol.Message) []*protocol.Message {
		replies = nil
		d.handle(transport.Incoming{Msg: &m, Reply: func(m *protocol.Message) { replies = append(replies, m) }})
		return replies
	}
	err := errors.Join(d.Send(protocol.Image, make([]byte, protocol.ChunkSize+1)), d.Send(protocol.Text, []byte("hi")))
	if err != nil {
		t.Fatal(err)
	}
	first, second := d.outbox[0].clip.ID, d.outbox[1].clip.ID
	d.AnnounceDevices()

	handle(protocol.Message{Ack: second})
	if got := handle(protocol.Message{Ready: true}); len(got) != 2 || got[0].Roster == nil || got[1].Clip.ID != first {
		t.Fatalf("sent %d messages", len(got))
	}
	if got := handle(protocol.Message{Need: &protocol.Need{ID: first, Indexes: []int{0, 1, 2, -1}}}); len(got) != 1 || got[0].Chunk.Index != 1 {
		t.Fatalf("answered with %d messages", len(got))
	}
	handle(protocol.Message{Ack: first})
	handle(protocol.Message{Ack: protocol.RosterAck})
	if got := handle(protocol.Message{Ready: true}); len(got) != 0 {
		t.Fatalf("repeated %d messages", len(got))
	}
	// The relay restarted and has nothing.
	if got := handle(protocol.Message{Ready: true, Gen: "new"}); len(got) != 1 || got[0].Roster == nil {
		t.Fatalf("sent %d messages to a new relay", len(got))
	}
	handle(protocol.Message{Ack: protocol.RosterAck, Gen: "new"})
	// Under a new key nobody has the clips.
	d.mu.Lock()
	err = d.changeKey(config.Group{Key: crypto.NewGroupKey(), Devices: d.state.Group().Devices})
	d.mu.Unlock()
	if got := handle(protocol.Message{Ready: true}); err != nil || len(got) != 2 {
		t.Fatalf("sent %d messages after the key changed, %v", len(got), err)
	}
}

func TestRelayCursorWaitsForIncompleteClips(t *testing.T) {
	devices := newGroup(t, []string{"a", "b"})
	a, b := devices[0], devices[1]
	clip := protocol.Clip{ID: "big", Origin: a.state.DeviceID(), Clock: 1, Type: protocol.Text, Size: protocol.ChunkSize + 1, Sent: 1}
	msgs := a.sealAll(clip, bytes.Repeat([]byte("x"), protocol.ChunkSize+1))
	msgs[0].Gen, msgs[0].Seq = "g", 3
	var asked []int
	b.handle(transport.Incoming{Msg: msgs[0], Reply: func(m *protocol.Message) { asked = m.Need.Indexes }})
	if _, seq := b.state.RelayCursor(); seq != 0 || !slices.Equal(asked, []int{1}) {
		t.Fatalf("cursor at %d, asked for %v", seq, asked)
	}
	b.receiveAll(msgs[1:])
	if gen, seq := b.state.RelayCursor(); gen != "g" || seq != 3 {
		t.Fatalf("cursor at %s %d", gen, seq)
	}
}

func TestForgedClipsChangeNothing(t *testing.T) {
	devices := newGroup(t, []string{"a", "b"})
	stranger := newGroup(t, []string{"stranger"})[0]
	b := devices[1]
	b.receive(stranger, protocol.Text, 1<<60, []byte("forged"))
	if b.cb.text() != "" || b.clock != 0 || len(b.clips(t)) != 0 {
		t.Fatal("a forged clip had an effect")
	}
}

func TestOlderClipsGoToHistoryOnly(t *testing.T) {
	devices := newGroup(t, []string{"a", "b"})
	a, b := devices[0], devices[1]
	b.receive(a, protocol.Text, 5, []byte("five"))
	b.receive(a, protocol.Text, 3, []byte("three"))
	if b.cb.text() != "five" || len(b.clips(t)) != 2 {
		t.Fatalf("clipboard %q, %d clips", b.cb.text(), len(b.clips(t)))
	}
	// The same after a restart.
	b2 := newDevice(t, b.state)
	b2.key = b.key
	b2.receive(a, protocol.Text, 4, []byte("four"))
	if b2.cb.text() != "" || len(b2.clips(t)) != 3 {
		t.Fatalf("clipboard %q, %d clips", b2.cb.text(), len(b2.clips(t)))
	}
	b2.receive(a, protocol.Text, 6, []byte("six"))
	if b2.cb.text() != "six" {
		t.Fatalf("clipboard %q", b2.cb.text())
	}
}

func TestFilesAreSavedOnceWhateverTheirAge(t *testing.T) {
	devices := newGroup(t, []string{"a", "b"})
	a, b := devices[0], devices[1]
	b.receive(a, protocol.Text, 5, []byte("newer"))
	clip := protocol.Clip{ID: "file", Origin: a.state.DeviceID(), Clock: 3, Type: protocol.File, Size: 9, Sent: time.Now().UnixMilli()}
	msgs := a.sealAll(clip, []byte("n.txt\x00abc"))
	b.receiveAll(msgs)
	b.receiveAll(msgs) // the relay came back hours later
	files, _ := os.ReadDir(b.state.Settings().DownloadDir)
	if len(files) != 1 || files[0].Name() != "n.txt" {
		t.Fatalf("saved %v", files)
	}
	if b.cb.text() != "newer" {
		t.Fatal("a file went to the clipboard")
	}
}

func TestUnseenCopyBeatsIncomingClip(t *testing.T) {
	devices := newGroup(t, []string{"a", "b"})
	a, b := devices[0], devices[1]
	b.cb.copyText("just copied")
	b.receive(a, protocol.Text, 1, []byte("incoming"))
	if b.cb.text() != "just copied" {
		t.Fatal("the user's copy was overwritten")
	}
	if clips := b.clips(t); len(clips) != 2 || string(clips[0].Data) != "just copied" {
		t.Fatal("the user's copy wasn't sent as the newer clip")
	}
}

func TestNewCopyBeatsOlderClipsThatArriveLater(t *testing.T) {
	devices := newGroup(t, []string{"a", "b"})
	a, b := devices[0], devices[1]
	b.cb.copyText("copied right after waking up")
	b.sendCopied()
	b.receive(a, protocol.Text, time.Now().Add(-time.Minute).UnixMilli(), []byte("copied while b slept"))
	if b.cb.text() != "copied right after waking up" {
		t.Fatal("an older clip took over the clipboard")
	}
}

func TestIncompleteClipsAreGivenUp(t *testing.T) {
	devices := newGroup(t, []string{"a", "b"}, newNetwork("net"))
	a, b := devices[0], devices[1]
	b.transports = b.connect(b.key)
	clip := protocol.Clip{ID: "big", Origin: a.state.DeviceID(), Clock: 1, Type: protocol.Text, Size: protocol.ChunkSize + 1, Sent: 1}
	msgs := a.sealAll(clip, bytes.Repeat([]byte("x"), protocol.ChunkSize+1))
	b.receiveAll(msgs[:1])
	longAgo := time.Now().Add(-giveUpAfter - time.Second)
	b.partials["big"].arrived = longAgo
	online := b.transports
	b.transports = nil
	b.requestMissing()
	if !b.partials["big"].arrived.After(longAgo) {
		t.Fatal("counted the time offline")
	}
	b.transports = online
	b.partials["big"].arrived = longAgo
	b.requestMissing()
	if len(b.partials) != 0 {
		t.Fatal("still waiting")
	}
	b.receiveAll(msgs)
	if len(b.cb.text()) != protocol.ChunkSize+1 {
		t.Fatal("cannot start over")
	}
}

func TestPauseAndFilter(t *testing.T) {
	d := newGroup(t, []string{"a"})[0]
	d.cb.copyText("ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789")
	d.sendCopied()
	if d.Status().Skipped != 1 {
		t.Error("a token wasn't held back")
	}
	d.Pause(true)
	d.cb.copyText("private")
	d.sendCopied()
	d.Pause(false)
	d.sendCopied()
	if len(d.clips(t)) != 0 {
		t.Error("sent something it shouldn't have")
	}
	d.cb.copyText("private") // on second thought
	d.sendCopied()
	if len(d.clips(t)) != 1 {
		t.Error("didn't resume")
	}
}

func TestCopyFromHistory(t *testing.T) {
	d := newGroup(t, []string{"a"})[0]
	if err := d.Send(protocol.Text, []byte("old")); err != nil {
		t.Fatal(err)
	}
	d.cb.copyText("new")
	if err := d.Copy(d.clips(t)[0].ID[:8]); err != nil {
		t.Fatal(err)
	}
	d.sendCopied()
	if d.cb.text() != "old" || len(d.clips(t)) != 2 {
		t.Fatalf("clipboard %q, %d clips", d.cb.text(), len(d.clips(t)))
	}
}

func TestSendLimits(t *testing.T) {
	d := newGroup(t, []string{"a"})[0]
	for _, size := range []int{0, protocol.MaxClipSize + 1} {
		if err := d.Send(protocol.Text, make([]byte, size)); err == nil {
			t.Errorf("sent %d bytes", size)
		}
	}
}
