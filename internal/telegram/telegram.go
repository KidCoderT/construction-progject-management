// Package telegram runs Fieldline's two Telegram bots over the Bot API with
// long polling, so no public URL or webhook is needed:
//
//   - the client bot links user accounts and delivers project notices
//   - the ops bot sends error alerts to the developer's chat
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// Bot is one bot token. Base is the API root, overridable for tests.
type Bot struct {
	Token string
	Base  string
}

// Error is a Bot API refusal, e.g. 403 when the user blocked the bot.
type Error struct {
	Code        int
	Description string
}

func (e *Error) Error() string { return fmt.Sprintf("telegram: %d %s", e.Code, e.Description) }

// Blocked reports whether err means the chat can't be messaged any more.
func Blocked(err error) bool {
	var te *Error
	return errors.As(err, &te) && (te.Code == 403 || te.Code == 400 && te.Description == "Bad Request: chat not found")
}

var client = &http.Client{Timeout: 70 * time.Second}

func (b *Bot) call(ctx context.Context, method string, params, out any) error {
	body, _ := json.Marshal(params)
	base := b.Base
	if base == "" {
		base = "https://api.telegram.org"
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/bot"+b.Token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("telegram %s: bad request", method)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		// url.Error repeats the URL, which holds the token; keep only the cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("telegram %s: %w", method, err)
	}
	defer res.Body.Close()
	var r struct {
		OK          bool            `json:"ok"`
		ErrorCode   int             `json:"error_code"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	if err := json.NewDecoder(res.Body).Decode(&r); err != nil {
		return fmt.Errorf("telegram %s: %s", method, res.Status)
	}
	if !r.OK {
		return &Error{Code: r.ErrorCode, Description: r.Description}
	}
	if out != nil {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}

// Username returns the bot's @username, without the @.
func (b *Bot) Username(ctx context.Context) (string, error) {
	var me struct {
		Username string `json:"username"`
	}
	err := b.call(ctx, "getMe", struct{}{}, &me)
	return me.Username, err
}

// Send posts plain text; Telegram turns the URLs in it into links.
func (b *Bot) Send(ctx context.Context, chatID int64, text string) error {
	return b.call(ctx, "sendMessage", map[string]any{"chat_id": chatID, "text": text, "link_preview_options": map[string]bool{"is_disabled": true}}, nil)
}

// Message is the part of an incoming message the bots use.
type Message struct {
	Text string `json:"text"`
	Chat struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"chat"`
}

// Poll long-polls for messages and calls handle for each one until ctx ends.
func (b *Bot) Poll(ctx context.Context, handle func(Message)) error {
	var offset int64
	for ctx.Err() == nil {
		var updates []struct {
			ID      int64    `json:"update_id"`
			Message *Message `json:"message"`
		}
		err := b.call(ctx, "getUpdates", map[string]any{"offset": offset, "timeout": 50, "allowed_updates": []string{"message"}}, &updates)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			var te *Error
			if errors.As(err, &te) && te.Code == 401 {
				return err // bad token: retrying won't help
			}
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
			continue
		}
		for _, u := range updates {
			offset = u.ID + 1
			if u.Message != nil {
				handle(*u.Message)
			}
		}
	}
	return nil
}
