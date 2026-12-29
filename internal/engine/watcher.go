package engine

import (
	"bytes"
	"crypto/sha256"

	"github.com/meetmehta0685/Clipboard-Sync/internal/clipboard"
)

// watcher tells what the user copies from what sync writes.
type watcher struct {
	cb    clipboard.Clipboard
	hash  [sha256.Size]byte // of the last content seen or written
	count int64             // change count at that time
}

func hash(c clipboard.Content) [sha256.Size]byte {
	return sha256.Sum256(append([]byte(c.Type+"\x00"), c.Data...))
}

// poll returns the clipboard's content if it changed since the last poll or
// write and isn't blank.
func (w *watcher) poll() (clipboard.Content, bool, error) {
	count, ok := w.cb.ChangeCount()
	if ok && count == w.count {
		return clipboard.Content{}, false, nil
	}
	c, err := w.cb.Read()
	if err != nil {
		return clipboard.Content{}, false, err
	}
	w.count = count
	h := hash(c)
	if h == w.hash {
		return clipboard.Content{}, false, nil
	}
	w.hash = h
	return c, len(bytes.TrimSpace(c.Data)) > 0, nil
}

// skipped makes copying the last content again count as a new copy, where the
// change count can tell.
func (w *watcher) skipped() {
	if _, ok := w.cb.ChangeCount(); ok {
		w.hash = [sha256.Size]byte{}
	}
}

// write puts c on the clipboard without a later poll taking it for a copy.
func (w *watcher) write(c clipboard.Content) error {
	if err := w.cb.Write(c); err != nil {
		return err
	}
	w.hash = hash(c)
	w.count, _ = w.cb.ChangeCount()
	return nil
}
