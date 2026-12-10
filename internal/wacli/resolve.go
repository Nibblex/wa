package wacli

import (
	"context"
	"fmt"
	"strings"
)

// Recipient is a send target resolved before asking the user to confirm, so
// the confirmation shows exactly who will receive the message.
type Recipient struct {
	To    string // value handed to `wacli send --to`
	Name  string // display name, empty when unknown
	Known bool   // present in the local chat list
	Self  bool   // the linked account itself (its own chat)
}

// Label renders the recipient for confirmations.
func (r Recipient) Label() string {
	if r.Self {
		return "yourself (your own chat) <" + r.To + ">"
	}
	if r.Name != "" && r.Name != r.To {
		return r.Name + " <" + r.To + ">"
	}
	return r.To
}

// AmbiguousError lists the candidates when a name matches several chats.
type AmbiguousError struct {
	Query      string
	Candidates []Recipient
}

func (e *AmbiguousError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%q matches several chats; use one of these JIDs:", e.Query)
	for _, c := range e.Candidates {
		b.WriteString("\n  " + c.Label())
	}
	return b.String()
}

// selfAliases are the words a caller may use for the linked account itself.
// They are input, not interface text: the Spanish ones stay because users
// and models speaking Spanish write them.
var selfAliases = map[string]bool{"me": true, "self": true, "myself": true, "yo": true, "mí": true, "yo mismo": true, "mí mismo": true, "a mí mismo": true}

// ResolveRecipient turns a JID, phone number, chat/contact name or "me"
// into one concrete target. Names must match exactly one chat or contact.
func (c *Client) ResolveRecipient(ctx context.Context, to string) (Recipient, error) {
	r, err := c.resolve(ctx, to)
	if err != nil {
		return r, err
	}
	jid := r.To
	if digits, ok := phoneDigits(jid); ok { // unknown number kept as +digits
		jid = digits + "@s.whatsapp.net"
	}
	if st, err := c.Status(ctx); err == nil && SameAccount(jid, st.LinkedJID) {
		r.To, r.Self, r.Known = jid, true, true
	}
	return r, nil
}

func (c *Client) resolve(ctx context.Context, to string) (Recipient, error) {
	to = strings.TrimSpace(to)
	if to == "" {
		return Recipient{}, fmt.Errorf("recipient is required")
	}
	if selfAliases[strings.ToLower(to)] {
		st, err := c.Status(ctx)
		if err != nil {
			return Recipient{}, err
		}
		if st.LinkedJID == "" {
			return Recipient{}, fmt.Errorf("WhatsApp is not linked")
		}
		jid, _, _ := strings.Cut(st.LinkedJID, "@")
		jid, _, _ = strings.Cut(jid, ":")
		return Recipient{To: jid + "@s.whatsapp.net"}, nil
	}

	if strings.Contains(to, "@") {
		r := Recipient{To: to}
		if ch, ok := c.chatByJID(ctx, to); ok {
			r.Name, r.Known = ch.Title(), true
		}
		return r, nil
	}

	if digits, ok := phoneDigits(to); ok {
		jid := digits + "@s.whatsapp.net"
		if ch, ok := c.chatByJID(ctx, jid); ok {
			return Recipient{To: jid, Name: ch.Title(), Known: true}, nil
		}
		// Unknown number: let wacli normalise it, show it as given.
		return Recipient{To: "+" + digits}, nil
	}

	chats, err := c.Chats(ctx, ChatQuery{Query: to, Limit: 50})
	if err != nil {
		return Recipient{}, err
	}
	var exact, partial []Recipient
	for _, ch := range chats {
		r := Recipient{To: ch.JID, Name: ch.Title(), Known: true}
		if strings.EqualFold(strings.TrimSpace(ch.Name), to) {
			exact = append(exact, r)
		} else if strings.Contains(strings.ToLower(ch.Name), strings.ToLower(to)) {
			partial = append(partial, r)
		}
	}
	switch {
	case len(exact) == 1:
		return exact[0], nil
	case len(exact) > 1:
		return Recipient{}, &AmbiguousError{Query: to, Candidates: exact}
	case len(partial) == 1:
		return partial[0], nil
	case len(partial) > 1:
		return Recipient{}, &AmbiguousError{Query: to, Candidates: cap10(partial)}
	}

	contacts, err := c.Contacts(ctx, to, 20)
	if err != nil {
		return Recipient{}, err
	}
	var found []Recipient
	for _, ct := range contacts {
		found = append(found, Recipient{To: ct.JID, Name: ct.Title()})
	}
	switch len(found) {
	case 0:
		return Recipient{}, fmt.Errorf("no chat or contact matches %q", to)
	case 1:
		return found[0], nil
	default:
		return Recipient{}, &AmbiguousError{Query: to, Candidates: cap10(found)}
	}
}

func (c *Client) chatByJID(ctx context.Context, jid string) (Chat, bool) {
	chats, err := c.Chats(ctx, ChatQuery{Query: jid, Limit: 10})
	if err != nil {
		return Chat{}, false
	}
	for _, ch := range chats {
		if strings.EqualFold(ch.JID, jid) {
			return ch, true
		}
	}
	return Chat{}, false
}

// phoneDigits accepts common phone formatting (+54 9 11 1234-5678) and
// returns the 7-15 digits, or false when s is not a phone number.
func phoneDigits(s string) (string, bool) {
	var b strings.Builder
	for i, r := range s {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '+' && i == 0:
		case r == ' ' || r == '-' || r == '.' || r == '(' || r == ')':
		default:
			return "", false
		}
	}
	n := b.Len()
	return b.String(), n >= 7 && n <= 15
}

func cap10(rs []Recipient) []Recipient {
	if len(rs) > 10 {
		return rs[:10]
	}
	return rs
}
