package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/meetmehta0685/Clipboard-Sync/internal/engine"
)

// Client controls a running daemon.
type Client struct{ http http.Client }

// NewClient returns a client for the daemon of the profile in dir.
func NewClient(dir string) *Client {
	return &Client{http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := new(net.Dialer).DialContext(ctx, "unix", socketPath(dir))
			if err != nil {
				return nil, errors.New("clipsyncd is not running; start it with `clipsyncd run` or `make up`")
			}
			return conn, nil
		},
	}}}
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://clipsyncd"+path+"?"+query.Encode(), body)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		var wrapped *url.Error
		if errors.As(err, &wrapped) { // drop the made-up URL
			err = wrapped.Err
		}
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(resp.Body)
		return nil, errors.New(strings.TrimSpace(string(msg)))
	}
	return resp, nil
}

// Call makes a request and decodes the answer into out, unless it is nil.
func (c *Client) Call(ctx context.Context, method, path string, query url.Values, body io.Reader, out any) error {
	resp, err := c.do(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Invite calls show with a link for a new device to use, and returns that
// device once it has.
func (c *Client) Invite(ctx context.Context, show func(link string) error) (name string, err error) {
	err = stream(ctx, c, "POST", "/invite", func(i Invitation) error {
		switch {
		case i.Link != "":
			return show(i.Link)
		case i.Error != "":
			return errors.New(i.Error)
		}
		name = i.Device.Name
		return nil
	})
	return name, err
}

// Events calls each for every event until ctx ends or the daemon stops.
func (c *Client) Events(ctx context.Context, each func(engine.Event) error) error {
	return stream(ctx, c, "GET", "/events", each)
}

func stream[T any](ctx context.Context, c *Client, method, path string, each func(T) error) error {
	resp, err := c.do(ctx, method, path, nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	for dec := json.NewDecoder(resp.Body); ; {
		var v T
		if err := dec.Decode(&v); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		if err := each(v); err != nil {
			return err
		}
	}
}
