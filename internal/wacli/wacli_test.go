package wacli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestPhoneDigits(t *testing.T) {
	for in, want := range map[string]string{
		"+54 9 11 1234-5678": "5491112345678",
		"(011) 4444.5555":    "01144445555",
		"Juan":               "",
		"12345":              "",
		"+5+4911":            "",
	} {
		got, ok := phoneDigits(in)
		if (want == "") == ok || (ok && got != want) {
			t.Errorf("phoneDigits(%q) = %q,%v want %q", in, got, ok, want)
		}
	}
}

func TestShortJID(t *testing.T) {
	for in, want := range map[string]string{
		"5491112345678@s.whatsapp.net":    "+5491112345678",
		"5491112345678:12@s.whatsapp.net": "+5491112345678",
		"120363000000000000@g.us":         "120363000000000000",
		"raro":                            "raro",
	} {
		if got := ShortJID(in); got != want {
			t.Errorf("ShortJID(%q) = %q want %q", in, got, want)
		}
	}
}

func TestBodyDoesNotRepeatQuote(t *testing.T) {
	m := Message{DisplayText: "> citado\nrespuesta", QuotedMsgID: "X"}
	if m.Body() != "" {
		t.Fatalf("got %q", m.Body())
	}
	m = Message{Text: "hola", DisplayText: "> citado\nhola", QuotedMsgID: "X"}
	if m.Body() != "hola" {
		t.Fatalf("got %q", m.Body())
	}
	m = Message{MediaType: "image", MediaCaption: "foto", DisplayText: "Sent image"}
	if m.Body() != "foto" {
		t.Fatalf("got %q", m.Body())
	}
}

func TestChatTitle(t *testing.T) {
	for _, c := range []struct {
		chat Chat
		want string
	}{
		{Chat{JID: "5491112345678@s.whatsapp.net", Name: "5491112345678@s.whatsapp.net"}, "+5491112345678"},
		{Chat{JID: "5491112345678@s.whatsapp.net"}, "+5491112345678"},
		{Chat{JID: "120363000000000000@g.us", Name: "Familia"}, "Familia"},
	} {
		if got := c.chat.Title(); got != c.want {
			t.Errorf("Title(%+v) = %q want %q", c.chat, got, c.want)
		}
	}
	if !SameAccount("5491112345678:12@s.whatsapp.net", "5491112345678@s.whatsapp.net") || SameAccount("1@g.us", "1@g.us") {
		t.Error("SameAccount")
	}
}

func TestErrorEnvelopeOnStderr(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "wacli")
	script := "#!/bin/sh\necho 'warning: something' >&2\necho '{\"success\":false,\"data\":null,\"error\":\"sql: no rows in result set\"}' >&2\nexit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	c := New()
	c.Bin = bin
	err := c.DeleteForMe(context.Background(), "1@s.whatsapp.net", "X")
	if err == nil || err.Error() != "not found in the local mirror" {
		t.Fatalf("got %v", err)
	}
}
