package engine

import (
	"bytes"
	"fmt"
	"regexp"

	"github.com/meetmehta0685/Clipboard-Sync/internal/clipboard"
	"github.com/meetmehta0685/Clipboard-Sync/internal/config"
	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
)

var secretPatterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"private key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
	{"AWS key", regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"GitHub token", regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{40,})\b`)},
	{"Slack token", regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`)},
	{"Stripe key", regexp.MustCompile(`\b[rs]k_live_[A-Za-z0-9]{20,}`)},
	{"API key", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{32,}`)},
	{"JWT", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)},
}

var cardNumber = regexp.MustCompile(`\b(?:\d{4}[ -]?){3}\d{4}\b|\b3\d{3}[ -]?\d{6}[ -]?\d{5}\b`)

// blocked returns why a copied clip must stay on this device, or "".
func blocked(c clipboard.Content, s config.Settings) string {
	switch {
	case c.Concealed:
		return "marked as concealed by the app it was copied from"
	case len(c.Data) > protocol.MaxClipSize:
		return fmt.Sprintf("too large (%d bytes)", len(c.Data))
	case c.Type == protocol.Image && !s.SyncImages:
		return "image sync is off"
	case c.Type != protocol.Text || !s.FilterSecrets:
		return ""
	}
	for _, p := range secretPatterns {
		if p.re.Match(c.Data) {
			return "looks like a " + p.name
		}
	}
	for rest := c.Data; ; {
		at := cardNumber.FindIndex(rest)
		if at == nil {
			return ""
		}
		if luhn(rest[at[0]:at[1]]) {
			return "looks like a card number"
		}
		rest = rest[at[0]+4:] // it may start after the first digits, which could be a year
	}
}

// luhn verifies a card number's check digit.
func luhn(number []byte) bool {
	digits := bytes.Map(func(r rune) rune {
		if r == ' ' || r == '-' {
			return -1
		}
		return r - '0'
	}, number)
	sum := 0
	for i, d := range digits {
		n := int(d)
		if (len(digits)-i)%2 == 0 {
			if n *= 2; n > 9 {
				n -= 9
			}
		}
		sum += n
	}
	return sum%10 == 0
}
