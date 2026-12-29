// Package clipboard reads and writes the system clipboard.
package clipboard

import (
	"context"
	"errors"
	"time"

	"golang.design/x/clipboard"

	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
)

// Content is a clipboard value.
type Content struct {
	Type string // protocol.Text or protocol.Image; empty if there is nothing we can sync
	Data []byte
	// Concealed is set when the app that copied it, such as a password
	// manager, marked it as sensitive. It must never leave the device.
	Concealed bool
}

// Clipboard is the system clipboard or a stand-in for it.
type Clipboard interface {
	Read() (Content, error)
	Write(Content) error
	// ChangeCount returns a number that changes whenever the clipboard does.
	// ok is false if the platform has none and the clipboard must be read to
	// find out.
	ChangeCount() (n int64, ok bool)
}

// System returns the system clipboard.
func System() (Clipboard, error) { return system{}, clipboard.Init() }

type system struct{}

// timeout bounds each call: on Linux the data comes from another app, which
// may hang.
const timeout = 2 * time.Second

func (s system) Read() (Content, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	before, _ := s.ChangeCount()

	c := Content{Type: protocol.Text}
	var err error
	if c.Data, err = clipboard.Read(ctx, clipboard.FmtText); errors.Is(err, clipboard.ErrNoData) {
		c.Type = protocol.Image
		c.Data, err = clipboard.Read(ctx, clipboard.FmtImage)
	}
	if errors.Is(err, clipboard.ErrNoData) {
		return Content{}, nil
	}
	if err != nil {
		return Content{}, err
	}
	if c.Concealed, err = clipboard.Sensitive(ctx); err != nil {
		return Content{}, err
	}
	// Don't judge a password by the marker of whatever replaced it.
	if after, _ := s.ChangeCount(); after != before {
		return Content{}, errors.New("clipboard changed while reading it")
	}
	return c, nil
}

func (system) Write(c Content) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	format := clipboard.FmtText
	if c.Type == protocol.Image {
		format = clipboard.FmtImage
	}
	_, err := clipboard.Write(ctx, format, c.Data)
	return err
}
