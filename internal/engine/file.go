package engine

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// saveFile saves a file clip to the download folder.
func (e *Engine) saveFile(data []byte) error {
	name, body, ok := bytes.Cut(data, []byte{0})
	if !ok {
		return errors.New("malformed file clip")
	}
	path, err := saveIn(e.state.Settings().DownloadDir, string(name), body)
	if err != nil {
		return err
	}
	e.emit("info", "saved "+path)
	return nil
}

// saveIn writes a new file in dir, called name or, if that is taken, something
// like it. name comes from another device, so only its last element is used.
func saveIn(dir, name string, body []byte) (path string, err error) {
	name = filepath.Base(strings.ReplaceAll(name, `\`, "/"))
	name = strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`<>:"|?*`, r) {
			return '_' // Windows doesn't allow these
		}
		return r
	}, name)
	if !filepath.IsLocal(name) || name == "." {
		name = "clip"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	path = filepath.Join(dir, name)
	for i := 1; ; i++ {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, os.ErrExist) {
			path = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = f.Write(body)
		return path, errors.Join(err, f.Close())
	}
}
