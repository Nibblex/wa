package wacli

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ErrChatNotFound means the local mirror has no row for that chat JID.
var ErrChatNotFound = errors.New("chat not in the local mirror")

// lockWait lets store-writing commands wait for the lock a just-stopped sync
// daemon is releasing.
const lockWait = "--lock-wait=15s"

// SetArchived archives or unarchives a chat on WhatsApp; the change reaches
// the phone. A running sync daemon performs it, so sync is not paused.
func (c *Client) SetArchived(ctx context.Context, jid string, archived bool) error {
	if strings.TrimSpace(jid) == "" {
		return errors.New("chat is required")
	}
	action := "unarchive"
	if archived {
		action = "archive"
	}
	var res struct {
		OK bool `json:"ok"`
	}
	if _, err := c.call(ctx, true, c.SendTimeout, &res, "chats", action, "--chat="+jid); err != nil {
		return err
	}
	if !res.OK {
		return fmt.Errorf("wacli did not confirm %s", action)
	}
	return nil
}

// DeleteForMe deletes one message for this account only, like WhatsApp's
// "Delete for me": it disappears from the phone and linked devices, not for
// the other people in the chat. wacli needs the store lock for it, so the
// sync daemon must be paused first (see package maint).
func (c *Client) DeleteForMe(ctx context.Context, chat, msgID string) error {
	if strings.TrimSpace(chat) == "" || strings.TrimSpace(msgID) == "" {
		return errors.New("chat and message id are required")
	}
	var res struct {
		Deleted bool `json:"deleted_for_me"`
	}
	if _, err := c.call(ctx, true, c.SendTimeout, &res, lockWait,
		"messages", "delete", "--chat="+chat, "--id="+msgID, "--for-me", "--delete-media"); err != nil {
		return err
	}
	if !res.Deleted {
		return errors.New("wacli did not confirm the deletion")
	}
	return nil
}

// ClearLocal removes one chat row and its messages from wacli's local mirror
// only; WhatsApp and the phone keep them. Needs the store lock.
func (c *Client) ClearLocal(ctx context.Context, jid string) (messages int, err error) {
	var res struct {
		Deleted  int `json:"deleted"`
		Messages int `json:"messages_deleted"`
	}
	_, err = c.call(ctx, true, c.ReadTimeout, &res, lockWait, "chats", "cleanup", "--jid="+jid, "--confirm")
	if err != nil {
		if strings.Contains(err.Error(), "chat not found") {
			return 0, ErrChatNotFound
		}
		return 0, err
	}
	if res.Deleted != 1 {
		return 0, ErrChatNotFound
	}
	return res.Messages, nil
}

// LeaveGroup leaves a group on WhatsApp; the other members see it. wacli
// needs the store lock for it, so the sync daemon must be paused first.
func (c *Client) LeaveGroup(ctx context.Context, jid string) error {
	jid = strings.TrimSpace(jid)
	if !strings.HasSuffix(jid, "@g.us") {
		return fmt.Errorf("%s is not a group", jid)
	}
	var res struct {
		Left bool `json:"left"`
	}
	if _, err := c.call(ctx, true, c.SendTimeout, &res, lockWait, "groups", "leave", "--jid="+jid); err != nil {
		return err
	}
	if !res.Left {
		return errors.New("wacli did not confirm leaving the group")
	}
	return nil
}

// Identities lists the JIDs a chat may be stored under: a person can have a
// phone-number row and a LID row. Groups and channels have only their JID.
func (c *Client) Identities(ctx context.Context, jid string) []string {
	jid = strings.TrimSpace(jid)
	out := []string{jid}
	if !strings.HasSuffix(jid, "@s.whatsapp.net") && !strings.HasSuffix(jid, "@lid") {
		return out
	}
	var res []struct {
		JID string `json:"jid"`
		LID string `json:"lid"`
	}
	if _, err := c.call(ctx, false, c.ReadTimeout, &res, "contacts", "resolve", "--", jid); err != nil {
		return out
	}
	seen := map[string]bool{jid: true}
	for _, r := range res {
		for _, j := range []string{r.JID, r.LID} {
			if j != "" && !seen[j] {
				seen[j] = true
				out = append(out, j)
			}
		}
	}
	return out
}
