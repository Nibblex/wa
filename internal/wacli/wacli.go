// Package wacli drives the wacli binary. wa never opens a WhatsApp session of
// its own: reads run with --read-only against wacli's local SQLite mirror, and
// sends are delegated by wacli to the running `wacli sync --follow` daemon, so
// every frontend shares one linked device.
package wacli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ErrTimeout means wacli did not answer in time. For sends the outcome is
// unknown: the message may or may not have left.
var ErrTimeout = errors.New("wacli did not answer in time")

// Client runs wacli commands.
type Client struct {
	Bin         string        // wacli binary; $WA_WACLI_BIN or "wacli"
	ReadTimeout time.Duration // local mirror reads
	SendTimeout time.Duration // sends and media downloads
}

// New returns a client with sane defaults.
func New() *Client {
	bin := strings.TrimSpace(os.Getenv("WA_WACLI_BIN"))
	if bin == "" {
		bin = "wacli"
	}
	return &Client{Bin: bin, ReadTimeout: 20 * time.Second, SendTimeout: 3 * time.Minute}
}

type envelope struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   *string         `json:"error"`
}

// call runs `wacli --json [--read-only] args...` and decodes the data field of
// the JSON envelope into out. It returns wacli's stderr (warnings) as well.
func (c *Client) call(ctx context.Context, write bool, timeout time.Duration, out any, args ...string) (string, error) {
	// wacli gets its own --timeout so it can stop cleanly; the process is
	// killed only if it overruns that by a margin.
	ctx, cancel := context.WithTimeout(ctx, timeout+5*time.Second)
	defer cancel()

	argv := []string{"--json", "--timeout=" + timeout.String()}
	if !write {
		argv = append(argv, "--read-only")
	}
	argv = append(argv, args...)

	cmd := exec.CommandContext(ctx, c.Bin, argv...)
	cmd.Stdin = nil // /dev/null: wacli must never wait for an interactive answer
	cmd.Env = env(write)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	runErr := cmd.Run()
	warn := strings.TrimSpace(stderr.String())
	name := args[0]
	for _, a := range args { // first non-flag word names the command in errors
		if !strings.HasPrefix(a, "-") {
			name = a
			break
		}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return warn, ErrTimeout
	}
	body := stdout.Bytes()
	if len(bytes.TrimSpace(body)) == 0 {
		// Some failures put the JSON error envelope on stderr instead.
		if l := lastLine(warn); strings.HasPrefix(l, "{") {
			body, warn = []byte(l), strings.TrimSpace(strings.TrimSuffix(warn, l))
		}
	}
	if len(bytes.TrimSpace(body)) == 0 {
		if runErr == nil {
			return warn, fmt.Errorf("wacli %s: empty output", name)
		}
		if warn != "" {
			return warn, fmt.Errorf("wacli %s: %s", name, lastLine(warn))
		}
		return warn, fmt.Errorf("wacli %s: %w", name, runErr)
	}

	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return warn, fmt.Errorf("wacli %s: invalid JSON: %w", name, err)
	}
	if !env.Success {
		msg := "unknown error"
		if env.Error != nil && strings.TrimSpace(*env.Error) != "" {
			msg = strings.TrimSpace(*env.Error)
		}
		if msg == "sql: no rows in result set" {
			msg = "not found in the local mirror"
		}
		return warn, errors.New(msg)
	}
	if out != nil && len(env.Data) > 0 && string(env.Data) != "null" {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return warn, fmt.Errorf("wacli %s: decode: %w", name, err)
		}
	}
	return warn, nil
}

func env(write bool) []string {
	out := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "WACLI_READONLY=") {
			out = append(out, kv)
		}
	}
	out = append(out, "NO_COLOR=1")
	if !write {
		out = append(out, "WACLI_READONLY=1")
	}
	return out
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[i+1:])
	}
	return s
}

// Status is the relevant part of `wacli doctor --json`.
type Status struct {
	StoreDir        string `json:"store_dir"`
	LinkedJID       string `json:"linked_jid"` // the account's own JID
	LockHeld        bool   `json:"lock_held"`
	LockOwnerPID    int    `json:"lock_owner_pid"`
	Authenticated   bool   `json:"authenticated"`
	SessionRevoked  bool   `json:"session_revoked"`
	Connected       bool   `json:"connected"`
	ConnectionState string `json:"connection_state"`
	FTSEnabled      bool   `json:"fts_enabled"`
	Store           *struct {
		Messages       int64  `json:"messages"`
		Chats          int64  `json:"chats"`
		Contacts       int64  `json:"contacts"`
		Groups         int64  `json:"groups"`
		LastSyncAt     string `json:"last_sync_at"`
		LastActivityAt string `json:"last_activity_at"`
	} `json:"store"`
	StoreError string `json:"store_error"`
}

// SyncRunning reports whether a wacli process (normally `sync --follow`) owns
// the store, which is what lets sends be delegated to it.
func (s Status) SyncRunning() bool { return s.LockHeld }

// Status runs `wacli doctor`.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var s Status
	_, err := c.call(ctx, false, c.ReadTimeout, &s, "doctor")
	return s, err
}

// Chat is one row of `wacli chats list`.
type Chat struct {
	JID           string    `json:"jid"`
	Kind          string    `json:"kind"`
	Name          string    `json:"name"`
	LastMessageTS time.Time `json:"last_message_ts"`
	Archived      bool      `json:"archived"`
	Pinned        bool      `json:"pinned"`
	MutedUntil    int64     `json:"muted_until"`
	Unread        bool      `json:"unread"`
	UnreadCount   int       `json:"unread_count"`
}

// Title is the chat name, or a readable form of its JID (wacli stores some
// chats, like the account's own, with the JID as name).
func (c Chat) Title() string {
	if n := strings.TrimSpace(c.Name); n != "" && n != c.JID {
		return n
	}
	return ShortJID(c.JID)
}

// Muted mirrors wacli's notion of a muted chat.
func (c Chat) Muted() bool {
	return c.MutedUntil == -1 || (c.MutedUntil > 0 && time.Now().Unix() < c.MutedUntil)
}

// ChatQuery filters Chats.
type ChatQuery struct {
	Query      string // substring of name or JID
	Limit      int
	UnreadOnly bool
}

// Chats lists chats, pinned first, then by latest activity.
func (c *Client) Chats(ctx context.Context, q ChatQuery) ([]Chat, error) {
	args := []string{"chats", "list", "--limit=" + strconv.Itoa(max(q.Limit, 1))}
	if s := strings.TrimSpace(q.Query); s != "" {
		args = append(args, "--query="+s)
	}
	if q.UnreadOnly {
		args = append(args, "--unread")
	}
	var chats []Chat
	_, err := c.call(ctx, false, c.ReadTimeout, &chats, args...)
	return chats, err
}

// Message is a stored message. wacli marshals store.Message mostly without
// JSON tags, so most keys are Go field names (decoding is case-insensitive).
type Message struct {
	ChatJID          string
	ChatName         string
	MsgID            string
	SenderJID        string
	SenderName       string
	Timestamp        time.Time
	FromMe           bool
	Text             string
	DisplayText      string
	QuotedMsgID      string `json:"quoted_msg_id"`
	QuotedSenderName string `json:"quoted_sender_name"`
	QuotedText       string `json:"quoted_text"`
	IsForwarded      bool
	ReactionToID     string
	ReactionEmoji    string
	MediaType        string
	MediaCaption     string
	Filename         string
	MimeType         string
	LocalPath        string
	Starred          bool
	Edited           bool
	Revoked          bool
	DeletedForMe     bool
}

// Body is the human text of a message, without the quoted part.
func (m Message) Body() string {
	if t := strings.TrimSpace(m.Text); t != "" {
		return t
	}
	if m.MediaType != "" {
		return strings.TrimSpace(m.MediaCaption)
	}
	d := strings.TrimSpace(m.DisplayText)
	if m.QuotedMsgID != "" && strings.HasPrefix(d, "> ") {
		return "" // DisplayText would repeat the quote
	}
	return d
}

// Deleted reports a revoked or deleted-for-me message.
func (m Message) Deleted() bool { return m.Revoked || m.DeletedForMe }

type messagePage struct {
	Messages []Message `json:"messages"`
}

// MessageQuery selects messages of one chat.
type MessageQuery struct {
	Chat   string // JID, phone number or exact local name
	Limit  int
	Before string // RFC3339 or YYYY-MM-DD
	After  string
}

// Messages returns the latest messages of a chat in chronological order.
func (c *Client) Messages(ctx context.Context, q MessageQuery) ([]Message, error) {
	if strings.TrimSpace(q.Chat) == "" {
		return nil, errors.New("chat is required")
	}
	args := []string{"messages", "list", "--chat=" + strings.TrimSpace(q.Chat), "--limit=" + strconv.Itoa(max(q.Limit, 1))}
	if s := strings.TrimSpace(q.Before); s != "" {
		args = append(args, "--before="+s)
	}
	if s := strings.TrimSpace(q.After); s != "" {
		args = append(args, "--after="+s)
	}
	var page messagePage
	if _, err := c.call(ctx, false, c.ReadTimeout, &page, args...); err != nil {
		return nil, err
	}
	msgs := page.Messages
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 { // wacli answers newest first
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	return msgs, nil
}

// Search runs a full-text search, newest match first.
func (c *Client) Search(ctx context.Context, query, chat string, limit int) ([]Message, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("query is required")
	}
	args := []string{"messages", "search", "--limit=" + strconv.Itoa(max(limit, 1))}
	if s := strings.TrimSpace(chat); s != "" {
		args = append(args, "--chat="+s)
	}
	args = append(args, "--", query) // a query starting with "-" is not a flag
	var page messagePage
	_, err := c.call(ctx, false, c.ReadTimeout, &page, args...)
	return page.Messages, err
}

// Contact is one row of `wacli contacts search`.
type Contact struct {
	JID        string `json:"jid"`
	Phone      string `json:"phone"`
	Name       string `json:"name"`
	Alias      string `json:"alias"`
	SystemName string `json:"system_name"`
}

// Title is the best display name of a contact.
func (c Contact) Title() string {
	for _, s := range []string{c.Alias, c.SystemName, c.Name} {
		if s = strings.TrimSpace(s); s != "" {
			return s
		}
	}
	if c.Phone != "" {
		return "+" + strings.TrimPrefix(c.Phone, "+")
	}
	return ShortJID(c.JID)
}

// Contacts searches synced contact metadata.
func (c *Client) Contacts(ctx context.Context, query string, limit int) ([]Contact, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("query is required")
	}
	var out []Contact
	_, err := c.call(ctx, false, c.ReadTimeout, &out, "contacts", "search", "--limit="+strconv.Itoa(max(limit, 1)), "--", query)
	return out, err
}

// SendResult describes an accepted send. Warnings holds anything wacli
// printed on stderr (skipped link preview, local history not saved...).
type SendResult struct {
	Sent         bool   `json:"sent"`
	To           string `json:"to"`
	ID           string `json:"id"`
	StoreWarning any    `json:"store_warning"`
	Warnings     string `json:"-"`
}

func (c *Client) send(ctx context.Context, args ...string) (SendResult, error) {
	var res SendResult
	warn, err := c.call(ctx, true, c.SendTimeout, &res, args...)
	res.Warnings = warn
	if err == nil && !res.Sent {
		err = errors.New("wacli did not confirm the send")
	}
	return res, err
}

// SendText sends text verbatim (wacli does not interpret escapes by default).
// self must be true to message the linked account itself: wacli refuses
// self-sends unless --allow-self is given.
func (c *Client) SendText(ctx context.Context, to, text string, self bool) (SendResult, error) {
	if strings.TrimSpace(to) == "" || strings.TrimSpace(text) == "" {
		return SendResult{}, errors.New("recipient and text are required")
	}
	args := []string{"send", "text", "--to=" + to, "--message=" + text}
	if self {
		args = append(args, "--allow-self")
	}
	return c.send(ctx, args...)
}

// SendFile sends a local file with an optional caption. wacli's --allow-self
// exists only for text, so files to the linked account itself are refused.
func (c *Client) SendFile(ctx context.Context, to, path, caption string) (SendResult, error) {
	if strings.TrimSpace(to) == "" || strings.TrimSpace(path) == "" {
		return SendResult{}, errors.New("recipient and file are required")
	}
	args := []string{"send", "file", "--to=" + to, "--file=" + path}
	if caption != "" {
		args = append(args, "--caption="+caption)
	}
	return c.send(ctx, args...)
}

// SameAccount reports whether two user JIDs name the same phone-number
// account, ignoring device suffixes.
func SameAccount(a, b string) bool {
	ua, sa, oka := strings.Cut(strings.TrimSpace(a), "@")
	ub, sb, okb := strings.Cut(strings.TrimSpace(b), "@")
	if !oka || !okb || sa != "s.whatsapp.net" || sb != "s.whatsapp.net" {
		return false
	}
	ua, _, _ = strings.Cut(ua, ":")
	ub, _, _ = strings.Cut(ub, ":")
	return ua != "" && ua == ub
}

// Media is the result of a media download.
type Media struct {
	Path      string `json:"path"`
	Bytes     int64  `json:"bytes"`
	MediaType string `json:"media_type"`
	Source    string `json:"source"`
}

// DownloadMedia fetches one message's media into dir. It runs read-only: it
// neither touches the session nor records the path in wacli's store.
func (c *Client) DownloadMedia(ctx context.Context, chat, msgID, dir string) (Media, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Media{}, err
	}
	return c.DownloadMediaTo(ctx, chat, msgID, dir+string(os.PathSeparator), false)
}

// DownloadMediaTo writes one message's media to out (a file, or a directory
// when it ends in a separator). Without retryOnPhone it runs read-only, straight
// from WhatsApp's servers. With it, media the servers no longer keep (HTTP
// 403/404/410) is requested again from the phone; a running sync daemon does
// that over its own connection, so sync is not paused.
func (c *Client) DownloadMediaTo(ctx context.Context, chat, msgID, out string, retryOnPhone bool) (Media, error) {
	if strings.TrimSpace(chat) == "" || strings.TrimSpace(msgID) == "" {
		return Media{}, errors.New("chat and message id are required")
	}
	args := []string{"media", "download", "--chat=" + strings.TrimSpace(chat), "--id=" + strings.TrimSpace(msgID), "--output=" + out}
	if retryOnPhone {
		args = append(args, "--retry-on-phone")
	}
	var m Media
	_, err := c.call(ctx, retryOnPhone, c.SendTimeout, &m, args...)
	return m, err
}

// ShortJID renders a JID for humans: +<number> for phone JIDs, the user part
// otherwise.
func ShortJID(jid string) string {
	user, server, ok := strings.Cut(jid, "@")
	if !ok || user == "" {
		return jid
	}
	if i := strings.IndexByte(user, ':'); i > 0 { // device suffix
		user = user[:i]
	}
	if server == "s.whatsapp.net" {
		return "+" + user
	}
	return user
}

// DefaultStoreDir mirrors wacli's default store location on Linux.
func DefaultStoreDir() string {
	if d := strings.TrimSpace(os.Getenv("WACLI_STORE_DIR")); d != "" {
		return d
	}
	if x := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); x != "" {
		return filepath.Join(x, "wacli")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".wacli"
	}
	return filepath.Join(home, ".local", "state", "wacli")
}

// MirrorSignature fingerprints wacli.db and its WAL. It changes whenever the
// sync daemon writes, which lets the TUI poll with a stat instead of a query.
func MirrorSignature(storeDir string) string {
	var b strings.Builder
	for _, name := range []string{"wacli.db", "wacli.db-wal"} {
		if fi, err := os.Stat(filepath.Join(storeDir, name)); err == nil {
			fmt.Fprintf(&b, "%d.%d;", fi.Size(), fi.ModTime().UnixNano())
		} else {
			b.WriteString("-;")
		}
	}
	return b.String()
}
