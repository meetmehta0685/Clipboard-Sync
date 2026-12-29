package store

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/meetmehta0685/Clipboard-Sync/internal/crypto"
	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
)

func TestStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clips.db")
	key := crypto.NewGroupKey()
	s, err := Open(path, key)
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1_700_000_000_000)
	for i, c := range []Clip{
		{ID: "AA1", Type: protocol.Text, Data: []byte("The Quick fox")},
		{ID: "AB2", Type: protocol.Text, Data: []byte("lazy dog")},
		{ID: "AC3", Type: protocol.File, Data: []byte("quick.txt\x00body")},
		{ID: "AD4", Type: protocol.Text, Data: []byte("quick again")},
	} {
		c.Origin, c.Created = "dev", now.Add(time.Duration(i)*time.Hour)
		if s.Has(c.ID) {
			t.Fatal("has a clip before it was added")
		}
		if err := s.Add(c); err != nil {
			t.Fatal(err)
		}
		if !s.Has(c.ID) || s.Has(c.ID[:2]) {
			t.Fatal("doesn't know what it has")
		}
	}
	ids := func(limit int, search string) (ids []string) {
		t.Helper()
		clips, err := s.List(limit, search)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range clips {
			ids = append(ids, c.ID)
		}
		return ids
	}
	expect := func(got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	expect(ids(2, ""), "AD4", "AC3")
	expect(ids(10, "QUICK"), "AD4", "AA1")

	c, err := s.Get("AA")
	if err != nil || string(c.Data) != "The Quick fox" || !c.Created.Equal(now) || c.Origin != "dev" {
		t.Fatalf("got %+v, %v", c, err)
	}
	if _, err := s.Get("zz"); err == nil {
		t.Fatal("found a clip that isn't there")
	}
	if _, err := s.Get("%"); err == nil {
		t.Fatal("treated the prefix as a pattern")
	}

	if err := s.Prune(3, now.Add(90*time.Minute)); err != nil {
		t.Fatal(err)
	}
	expect(ids(10, ""), "AD4", "AC3")
	if err := s.Prune(0, time.Time{}); err != nil {
		t.Fatal(err)
	}
	expect(ids(10, ""), "AD4", "AC3")
	s.Close()

	if b, _ := os.ReadFile(path); bytes.Contains(b, []byte("quick again")) {
		t.Fatal("contents are readable on disk")
	}
	if s, err = Open(path, key); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	expect(ids(10, ""), "AD4", "AC3")
	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	expect(ids(10, ""))
}

func TestPreview(t *testing.T) {
	for want, c := range map[string]Clip{
		"a b":                   {Type: protocol.Text, Data: []byte(" a\n\tb ")},
		"\uFFFD[31mred":         {Type: protocol.Text, Data: []byte("\x1b[31mred")},
		"éé…":                   {Type: protocol.Text, Data: []byte("ééé")},
		"[file a.txt, 3 bytes]": {Type: protocol.File, Data: []byte("a.txt\x00abc")},
		"[image, 4 bytes]":      {Type: protocol.Image, Data: []byte("\x89PNG")},
	} {
		n := 10
		if want == "éé…" {
			n = 2
		}
		if got := c.Preview(n); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
