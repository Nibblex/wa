package tui

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nibblex/wa/internal/i18n"
	"github.com/Nibblex/wa/internal/wacli"
)

func TestMediaCachePath(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", "/tmp/xdg")
	got := mediaCachePath(wacli.Message{ChatJID: "5491112345678@s.whatsapp.net", MsgID: "3EB0/../x", MimeType: "audio/ogg; codecs=opus"})
	if filepath.Dir(got) != "/tmp/xdg/wa/media" || !strings.HasSuffix(got, "5491112345678_3EB0____x.ogg") {
		t.Fatalf("got %q", got)
	}
	for mime, ext := range map[string]string{"audio/mp4": ".m4a", "audio/mpeg": ".mp3", "AUDIO/OGG": ".ogg", "x/y": ".bin",
		"image/jpeg": ".jpg", "image/webp": ".webp", "video/mp4": ".mp4"} {
		if mediaExt(mime) != ext {
			t.Errorf("mediaExt(%q) = %q", mime, mediaExt(mime))
		}
	}
}

func TestClock(t *testing.T) {
	for d, want := range map[time.Duration]string{0: "0:00", 7300 * time.Millisecond: "0:07", 75 * time.Second: "1:15", 10 * time.Minute: "10:00"} {
		if clock(d) != want {
			t.Errorf("clock(%v) = %q want %q", d, clock(d), want)
		}
	}
}

func TestMediaError(t *testing.T) {
	gone := errors.New("download failed with status code 403")
	cases := map[i18n.Lang]map[string]string{
		i18n.English: {
			"media recovery error for x: download: invalid media hmac": "WhatsApp no longer keeps this audio and the phone's re-upload arrives unreadable",
			"media recovery: not_on_phone":                             "it is not on the phone either",
			"media recovery: no_response":                              "the phone did not answer",
			"store is locked":                                          "; from the phone: store is locked",
		},
		i18n.Spanish: {
			"media recovery error for x: download: invalid media hmac": "WhatsApp ya no guarda este audio y el reenvío del teléfono llega ilegible",
			"media recovery: not_on_phone":                             "tampoco está en el teléfono",
			"media recovery: no_response":                              "el teléfono no respondió",
			"store is locked":                                          "; desde el teléfono: store is locked",
		},
	}
	for l, want := range cases {
		useLang(t, l)
		for phone, w := range want {
			if got := mediaError("this audio", gone, errors.New(phone)).Error(); !strings.Contains(got, w) {
				t.Errorf("%s: %q → %q, want …%s…", l, phone, got, w)
			}
		}
	}
}

func TestHintsFitAndKeepHelpLast(t *testing.T) {
	items := []string{"enter write", "m messages", "/ filter", "space mark", "q quit"}
	full := hints(200, "? help", items...)
	if full != "enter write · m messages · / filter · space mark · q quit · ? help" {
		t.Fatalf("full: %q", full)
	}
	for w := 6; w < 80; w++ {
		got := hints(w, "? help", items...)
		if len([]rune(got)) > w || !strings.HasSuffix(got, "? help") {
			t.Fatalf("width %d: %q", w, got)
		}
	}
	if got := hints(30, "? help", items...); got != "enter write · ? help" {
		t.Fatalf("lowest priority should go first: %q", got)
	}
	if got := hints(40, "", "enter send", "esc back"); got != "enter send · esc back" {
		t.Fatalf("no tail: %q", got)
	}
}
