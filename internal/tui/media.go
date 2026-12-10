package tui

// Media cache shared by the audio player and the image/video viewer. Files
// come read-only from WhatsApp's servers or, once those dropped them, are
// re-requested from the phone through the sync daemon.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Nibblex/wa/internal/wacli"
)

const (
	mediaCacheTTL = 30 * 24 * time.Hour
	mediaCacheMax = 500 << 20 // bytes; oldest files go first
)

// mediaCacheDir is ~/.cache/wa/media (or $XDG_CACHE_HOME/wa/media).
func mediaCacheDir() string {
	return filepath.Join(cacheRoot(), "wa", "media")
}

func cacheRoot() string {
	if x := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); x != "" {
		return x
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache")
}

// mediaCachePath names the cached file for a message.
func mediaCachePath(msg wacli.Message) string {
	safe := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
				return r
			}
			return '_'
		}, s)
	}
	user, _, _ := strings.Cut(msg.ChatJID, "@")
	return filepath.Join(mediaCacheDir(), safe(user)+"_"+safe(msg.MsgID)+mediaExt(msg.MimeType))
}

func mediaExt(mime string) string {
	mime, _, _ = strings.Cut(strings.ToLower(mime), ";")
	switch strings.TrimSpace(mime) {
	case "audio/ogg", "audio/opus":
		return ".ogg"
	case "audio/mp4", "audio/m4a", "audio/aac":
		return ".m4a"
	case "audio/mpeg", "audio/mp3":
		return ".mp3"
	case "audio/wav", "audio/x-wav":
		return ".wav"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "video/mp4":
		return ".mp4"
	case "video/3gpp":
		return ".3gp"
	case "video/quicktime":
		return ".mov"
	case "video/webm":
		return ".webm"
	}
	return ".bin"
}

// pruneMediaCache drops files older than mediaCacheTTL, then the oldest ones
// until the cache fits in mediaCacheMax. It also removes the audio-only cache
// of earlier versions.
func pruneMediaCache() {
	_ = os.RemoveAll(filepath.Join(cacheRoot(), "wa", "audio"))
	dir := mediaCacheDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type file struct {
		path string
		size int64
		mod  time.Time
	}
	var files []file
	var total int64
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if time.Since(fi.ModTime()) > mediaCacheTTL || strings.HasSuffix(e.Name(), ".part") && time.Since(fi.ModTime()) > time.Hour {
			_ = os.Remove(p)
			continue
		}
		files = append(files, file{p, fi.Size(), fi.ModTime()})
		total += fi.Size()
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for _, f := range files {
		if total <= mediaCacheMax {
			break
		}
		if os.Remove(f.path) == nil {
			total -= f.size
		}
	}
}

// fetchMedia returns the cached file for msg, downloading it first if needed.
// noun names the media for error messages, untranslated ("this photo"…).
func fetchMedia(wa *wacli.Client, msg wacli.Message, noun string) (string, error) {
	path := mediaCachePath(msg)
	if fi, err := os.Stat(path); err == nil && fi.Size() > 0 {
		now := time.Now()
		_ = os.Chtimes(path, now, now) // recently used: prune it last
		return path, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	// Download under a temporary name so an interrupted transfer is never
	// mistaken for a cached file.
	part := path + ".part"
	defer os.Remove(part)
	ctx := context.Background()
	if _, err := wa.DownloadMediaTo(ctx, msg.ChatJID, msg.MsgID, part, false); err != nil {
		// Expired on WhatsApp's servers: ask the phone to upload it again.
		if _, err2 := wa.DownloadMediaTo(ctx, msg.ChatJID, msg.MsgID, part, true); err2 != nil {
			return "", mediaError(noun, err, err2)
		}
	}
	if fi, err := os.Stat(part); err != nil || fi.Size() == 0 {
		return "", errors.New(tr("wacli left no downloaded file"))
	}
	return path, os.Rename(part, path)
}

// mediaError explains why neither WhatsApp's servers nor the phone gave us
// the file. Servers keep media about two weeks (then 403/404/410). Since
// late September 2026 phones re-upload expired media under a key that does
// not travel with the message, so it fails its HMAC check; WhatsApp Web fails
// the same way (wacli issue #462).
func mediaError(noun string, server, phone error) error {
	noun = tr(noun)
	s, p := server.Error(), strings.ToLower(phone.Error())
	expired := strings.Contains(s, "403") || strings.Contains(s, "404") || strings.Contains(s, "410")
	switch {
	case expired && strings.Contains(p, "hmac"):
		return errors.New(tr("WhatsApp no longer keeps %s and the phone's re-upload arrives unreadable (a WhatsApp fault since late September); open it on the phone", noun))
	case expired && (strings.Contains(p, "not_on_phone") || strings.Contains(p, "not on phone")):
		return errors.New(tr("WhatsApp no longer keeps %s and it is not on the phone either", noun))
	case expired && (strings.Contains(p, "no_response") || strings.Contains(p, "no response") || strings.Contains(p, "timed out")):
		return errors.New(tr("WhatsApp no longer keeps %s and the phone did not answer; try again with the phone online", noun))
	}
	return errors.New(tr("%v; from the phone: %v", server, phone))
}
