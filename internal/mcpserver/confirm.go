package mcpserver

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The confirmation uses MCP multi round-trip requests (SEP-2322): the first
// call returns an elicitation as an input request and the client retries the
// same call with the user's answer. On older protocol versions the SDK's
// server middleware performs the classic elicitation/create round trip and
// re-invokes the handler the same way, so one code path serves both.
//
// Every retry is a fresh request with its own arguments, so the server must
// prove that what it is about to send is what the user approved. The
// RequestState handed to the client is an HMAC over the exact action
// (resolved recipient, text or file identity), with an expiry and a nonce
// that can be spent once. A forged, altered, expired or replayed state sends
// nothing.

const (
	confirmKey = "confirm_send"
	stateTTL   = 10 * time.Minute
)

type gate struct {
	key    []byte
	schema map[string]any // the confirm checkbox, in the dialog's language

	mu    sync.Mutex
	spent map[string]time.Time // nonce -> expiry
}

func newGate(schema map[string]any) *gate {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic("wa: no randomness for confirmation keys: " + err.Error())
	}
	return &gate{key: key, schema: schema, spent: map[string]time.Time{}}
}

// run asks for confirmation of action, or performs it when the request
// carries a valid, approved, unspent confirmation for exactly that action.
func (g *gate) run(req *mcp.CallToolRequest, action, prompt string, do func() *mcp.CallToolResult) *mcp.CallToolResult {
	p := req.Params
	if len(p.InputResponses) == 0 && p.RequestState == "" {
		return &mcp.CallToolResult{
			InputRequests: mcp.InputRequestMap{confirmKey: &mcp.ElicitParams{Message: prompt, RequestedSchema: g.schema}},
			RequestState:  g.sign(action, time.Now().Add(stateTTL)),
		}
	}

	nonce, err := g.verify(p.RequestState, action, time.Now())
	if err != nil {
		return fail("not sent: %v", err)
	}
	answer, _ := p.InputResponses[confirmKey].(*mcp.ElicitResult)
	if ok, why := approved(answer); !ok {
		g.spend(nonce, time.Now()) // a refusal also burns the token
		return fail("not sent: %s", why)
	}
	if !g.spend(nonce, time.Now()) {
		return fail("not sent: this confirmation was already used")
	}
	return do()
}

// confirmSchema is the single unticked checkbox the user must tick.
func confirmSchema(title, description string) map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"confirm": map[string]any{
				"type":        "boolean",
				"title":       title,
				"description": description,
				"default":     false,
			},
		},
		"required": []string{"confirm"},
	}
}

// approved: only "accept" with confirm=true is a yes.
func approved(r *mcp.ElicitResult) (bool, string) {
	if r == nil {
		return false, "no confirmation answer was received"
	}
	switch r.Action {
	case "accept":
		if v, ok := r.Content["confirm"].(bool); ok && v {
			return true, ""
		}
		return false, "the user submitted the confirmation without ticking it"
	case "decline":
		return false, "the user declined"
	case "cancel":
		return false, "the user cancelled"
	}
	return false, "unexpected confirmation answer " + r.Action
}

// state layout: nonce(16) | expiry unix nanos(8) | HMAC-SHA256(32)
func (g *gate) sign(action string, exp time.Time) string {
	buf := make([]byte, 24, 56)
	if _, err := rand.Read(buf[:16]); err != nil {
		panic("wa: no randomness for confirmation nonce: " + err.Error())
	}
	binary.BigEndian.PutUint64(buf[16:24], uint64(exp.UnixNano()))
	return base64.RawURLEncoding.EncodeToString(append(buf, g.mac(buf, action)...))
}

func (g *gate) verify(state, action string, now time.Time) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(state)
	if err != nil || len(raw) != 56 {
		return "", errors.New("confirmation state is missing or malformed")
	}
	head, sum := raw[:24], raw[24:]
	if !hmac.Equal(sum, g.mac(head, action)) {
		return "", errors.New("the confirmation does not match this exact recipient and content")
	}
	if now.UnixNano() > int64(binary.BigEndian.Uint64(head[16:24])) {
		return "", errors.New("the confirmation expired")
	}
	return string(head[:16]), nil
}

func (g *gate) mac(head []byte, action string) []byte {
	m := hmac.New(sha256.New, g.key)
	m.Write(head)
	m.Write([]byte(action))
	return m.Sum(nil)
}

// spend marks a nonce used; false if it already was.
func (g *gate) spend(nonce string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for n, exp := range g.spent {
		if now.After(exp) {
			delete(g.spent, n)
		}
	}
	if _, used := g.spent[nonce]; used {
		return false
	}
	g.spent[nonce] = now.Add(stateTTL + time.Minute)
	return true
}
