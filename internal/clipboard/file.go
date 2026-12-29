package clipboard

import (
	"errors"
	"os"

	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
)

// File is the path of a text file that stands in for the clipboard, so that
// several daemons can run on one machine without sharing its clipboard.
type File string

func (f File) Read() (Content, error) {
	b, err := os.ReadFile(string(f))
	if errors.Is(err, os.ErrNotExist) {
		return Content{}, nil
	}
	return Content{Type: protocol.Text, Data: b}, err
}

func (f File) Write(c Content) error {
	if c.Type != protocol.Text {
		return errors.New("a file clipboard only holds text")
	}
	tmp := string(f) + ".tmp"
	if err := os.WriteFile(tmp, c.Data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, string(f))
}

func (File) ChangeCount() (int64, bool) { return 0, false }
