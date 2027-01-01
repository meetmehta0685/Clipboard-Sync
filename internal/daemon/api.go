package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/meetmehta0685/Clipboard-Sync/internal/config"
	"github.com/meetmehta0685/Clipboard-Sync/internal/engine"
	"github.com/meetmehta0685/Clipboard-Sync/internal/pairing"
	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
)

// Status is the answer to GET /status.
type Status struct {
	engine.Status
	Device  string `json:"device"` // this device's ID
	Name    string `json:"name"`
	Relay   string `json:"relay"`
	Devices int    `json:"devices"`
}

// HistoryItem is an element of the answer to GET /history.
type HistoryItem struct {
	ID      string    `json:"id"`
	Device  string    `json:"device"` // name of the device that sent it
	Created time.Time `json:"created"`
	Preview string    `json:"preview"`
}

// Invitation is a line of the answer to POST /invite: first the link, then
// the device that used it or what went wrong.
type Invitation struct {
	Link   string         `json:"link,omitempty"`
	Device *config.Device `json:"device,omitempty"`
	Error  string         `json:"error,omitempty"`
}

// handler serves the API. Every answer is JSON; /invite and /events send
// several values as things happen.
func (d *daemon) handler() http.Handler {
	mux := http.NewServeMux()
	handle := func(pattern string, f func(*http.Request) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			v, err := f(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(v)
		})
	}

	handle("GET /status", func(*http.Request) (any, error) {
		s, g := d.state.Settings(), d.state.Group()
		return Status{Status: d.engine.Status(), Device: d.state.DeviceID(), Name: s.Name, Relay: s.Relay, Devices: len(g.Devices)}, nil
	})
	handle("POST /pause", func(*http.Request) (any, error) {
		d.engine.Pause(true)
		return nil, nil
	})
	handle("POST /resume", func(*http.Request) (any, error) {
		d.engine.Pause(false)
		return nil, nil
	})

	handle("GET /history", func(r *http.Request) (any, error) {
		limit, err := strconv.Atoi(r.FormValue("limit"))
		if err != nil {
			return nil, err
		}
		clips, err := d.history.List(limit, r.FormValue("search"))
		items := []HistoryItem{}
		for _, c := range clips {
			from, _ := d.state.Device(c.Origin)
			items = append(items, HistoryItem{ID: c.ID, Device: from.Name, Created: c.Created, Preview: c.Preview(120)})
		}
		return items, err
	})
	handle("DELETE /history", func(*http.Request) (any, error) { return nil, d.engine.ClearHistory() })
	handle("POST /copy", func(r *http.Request) (any, error) { return nil, d.engine.Copy(r.FormValue("id")) })
	handle("POST /send", func(r *http.Request) (any, error) {
		data, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, protocol.MaxClipSize))
		if err != nil {
			return nil, err
		}
		if name := r.URL.Query().Get("file"); name != "" {
			return nil, d.engine.Send(protocol.File, append([]byte(name+"\x00"), data...))
		}
		return nil, d.engine.Send(protocol.Text, data)
	})

	handle("GET /devices", func(*http.Request) (any, error) { return d.state.Group().Devices, nil })
	handle("DELETE /devices/{id}", func(r *http.Request) (any, error) {
		return nil, d.removeDevice(r.Context(), r.PathValue("id"))
	})
	handle("POST /leave", func(*http.Request) (any, error) {
		return nil, d.engine.SwitchGroup(d.state.LeaveGroup)
	})
	handle("POST /join", func(r *http.Request) (any, error) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
		defer cancel()
		group, inviter, err := pairing.Join(ctx, d.state, r.FormValue("link"))
		if err != nil {
			return nil, err
		}
		return inviter, d.engine.SwitchGroup(func() error { return d.state.JoinGroup(group) })
	})
	mux.HandleFunc("POST /invite", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
		defer cancel()
		device, err := pairing.Invite(ctx, d.state, func(link string) { push(w, Invitation{Link: link}) })
		if err != nil {
			push(w, Invitation{Error: err.Error()})
			return
		}
		d.engine.AnnounceDevices()
		push(w, Invitation{Device: &device})
	})

	handle("GET /config", func(*http.Request) (any, error) { return d.state.Settings(), nil })
	handle("PUT /config/{key}", func(r *http.Request) (any, error) {
		key := strings.ToLower(r.PathValue("key"))
		if err := d.state.Set(key, r.FormValue("value")); err != nil {
			return nil, err
		}
		switch key {
		case "relay", "lan", "lan_port":
			d.engine.Regroup()
		case "name":
			d.engine.AnnounceDevices()
		}
		return nil, nil
	})

	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		events, cancel := d.engine.Subscribe()
		defer cancel()
		_ = http.NewResponseController(w).Flush() // tells the client it is subscribed
		for {
			select {
			case ev := <-events:
				push(w, ev)
			case <-r.Context().Done():
				return
			}
		}
	})
	return mux
}

func push(w http.ResponseWriter, v any) {
	_ = json.NewEncoder(w).Encode(v)
	_ = http.NewResponseController(w).Flush()
}
