package pairing

import (
	"context"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/meetmehta0685/Clipboard-Sync/internal/config"
	"github.com/meetmehta0685/Clipboard-Sync/internal/hub"
	"github.com/meetmehta0685/Clipboard-Sync/internal/keystore"
	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
)

func newState(t *testing.T, name, relay string) *config.State {
	t.Helper()
	dir := t.TempDir()
	s, err := config.Load(dir, keystore.File(filepath.Join(dir, "secrets.json")))
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{"name": name, "relay": relay} {
		if err := s.Set(key, value); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func startRelay(t *testing.T) string {
	srv := httptest.NewServer(hub.New())
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestPairing(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	laptop := newState(t, "Meet's laptop & co", startRelay(t))
	desktop := newState(t, "desktop", "")

	links := make(chan string, 1)
	var added config.Device
	var inviteErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		added, inviteErr = Invite(ctx, laptop, func(link string) { links <- link })
	}()
	link := <-links

	inv, err := parseLink(link)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Join(ctx, laptop, link); err == nil {
		t.Fatal("a device paired with itself")
	}
	// Someone who found the room but doesn't know the code gets nothing.
	conn, err := inv.dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(conn.Send(ctx, &protocol.Message{Join: []byte("junk")}), conn.Close()); err != nil {
		t.Fatal(err)
	}
	impostor := inv
	impostor.key = newState(t, "impostor", "").Identity.PublicKey().Bytes()
	answered, stop := context.WithCancel(ctx)
	go func() {
		<-done
		time.Sleep(100 * time.Millisecond) // for the answer to arrive
		stop()
	}()
	if _, _, err := Join(answered, newState(t, "victim", ""), impostor.link()); err == nil {
		t.Fatal("took a group from someone other than the inviter")
	}
	<-done
	if inviteErr != nil {
		t.Fatal(inviteErr)
	}

	// The victim used up that invite, so make another.
	done = make(chan struct{})
	go func() {
		defer close(done)
		added, inviteErr = Invite(ctx, laptop, func(link string) { links <- link })
	}()
	b, inviter, err := Join(ctx, desktop, " "+<-links+"\n")
	if err != nil || inviter != "Meet's laptop & co" {
		t.Fatalf("joined %q, %v", inviter, err)
	}
	<-done
	if inviteErr != nil || added.Name != "desktop" {
		t.Fatalf("added %q, %v", added.Name, inviteErr)
	}
	if err := desktop.JoinGroup(b); err != nil {
		t.Fatal(err)
	}
	a := laptop.Group()
	if a.Key.Room() != b.Key.Room() || desktop.Settings().Relay != laptop.Settings().Relay {
		t.Fatal("they aren't in the same group")
	}
	for _, s := range []*config.State{laptop, desktop} {
		for _, id := range []string{laptop.DeviceID(), desktop.DeviceID()} {
			if _, ok := s.Device(id); !ok {
				t.Errorf("%s doesn't know %s", s.Settings().Name, id)
			}
		}
	}
}

func TestParseLinkRejectsPartialLinks(t *testing.T) {
	link := invite{relay: "https://relay.example", name: "x", key: make([]byte, 32), code: make([]byte, 16)}.link()
	if _, err := parseLink(link); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "https://relay.example/", strings.Replace(link, "code=AA", "code=", 1), strings.Replace(link, "key=", "k=", 1), link[:len(link)/2]} {
		if _, err := parseLink(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
