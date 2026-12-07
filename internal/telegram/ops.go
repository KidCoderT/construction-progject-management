package telegram

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"fieldline/internal/store"
)

// OpsChatSetting is the settings key holding the developer's alerts chat.
const OpsChatSetting = "telegram_ops_chat"

// alertEvery is how often the same error message may alert again.
const alertEvery = 10 * time.Minute

// Alerts wraps a slog handler: every Error record is also sent to the ops
// chat. Repeats of one message are muted for alertEvery and counted.
type Alerts struct {
	slog.Handler
	send  func(string)
	attrs []slog.Attr
	state *alertState
}

type alertState struct {
	mu   sync.Mutex
	last map[string]time.Time
	held map[string]int
}

// NewAlerts sends error logs to chatID through b, in the background.
func NewAlerts(next slog.Handler, b *Bot, chatID int64) *Alerts {
	host, _ := os.Hostname()
	return &Alerts{Handler: next, state: &alertState{last: map[string]time.Time{}, held: map[string]int{}}, send: func(text string) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := b.Send(ctx, chatID, "🚨 Fieldline on "+host+"\n"+text); err != nil {
				// Not slog.Error: that would alert about the alert.
				fmt.Fprintln(os.Stderr, "ops alert failed:", err)
			}
		}()
	}}
}

func (a *Alerts) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelError {
		if text, ok := a.state.take(r.Message, time.Now()); ok {
			var b strings.Builder
			b.WriteString(r.Message + text)
			for _, at := range a.attrs {
				fmt.Fprintf(&b, "\n%s: %v", at.Key, at.Value)
			}
			r.Attrs(func(at slog.Attr) bool {
				fmt.Fprintf(&b, "\n%s: %v", at.Key, at.Value)
				return true
			})
			a.send(b.String())
		}
	}
	return a.Handler.Handle(ctx, r)
}

func (a *Alerts) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &Alerts{Handler: a.Handler.WithAttrs(attrs), send: a.send, attrs: append(a.attrs[:len(a.attrs):len(a.attrs)], attrs...), state: a.state}
}

func (a *Alerts) WithGroup(name string) slog.Handler {
	return &Alerts{Handler: a.Handler.WithGroup(name), send: a.send, attrs: a.attrs, state: a.state}
}

// take decides whether msg may alert now, and notes how many repeats were
// muted since the last alert.
func (s *alertState) take(msg string, now time.Time) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if last, ok := s.last[msg]; ok && now.Sub(last) < alertEvery {
		s.held[msg]++
		return "", false
	}
	note := ""
	if n := s.held[msg]; n > 0 {
		note = fmt.Sprintf(" (+%d more since the last alert)", n)
	}
	s.last[msg], s.held[msg] = now, 0
	return note, true
}

// OpsChat loads the saved alerts chat; 0 means not connected yet.
func OpsChat(ctx context.Context, st *store.Store) (int64, error) {
	v, err := st.Setting(ctx, OpsChatSetting)
	if err != nil || v == "" {
		return 0, err
	}
	return strconv.ParseInt(v, 10, 64)
}

// ConnectOps prints a t.me link, waits for /start from it and saves that chat
// as the alerts chat. The server must not be polling the same bot meanwhile.
func ConnectOps(ctx context.Context, b *Bot, st *store.Store, out func(string)) error {
	name, err := b.Username(ctx)
	if err != nil {
		return fmt.Errorf("check TELEGRAM_OPS_TOKEN: %w", err)
	}
	code := rand.Text()[:8]
	out(fmt.Sprintf("Open this link on the phone or computer that should get alerts, and tap Start:\n\n  https://t.me/%s?start=%s\n\nWaiting up to 10 minutes...", name, code))
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	var chat int64
	err = b.Poll(ctx, func(m Message) {
		if chat == 0 && m.Chat.Type == "private" && store.NormalizeTelegramCode(m.Text) == code {
			chat = m.Chat.ID
			cancel()
		}
	})
	if err != nil {
		return err
	}
	if chat == 0 {
		return errors.New("no /start arrived within 10 minutes; run the command again")
	}
	if err := st.SetSetting(context.Background(), OpsChatSetting, strconv.FormatInt(chat, 10)); err != nil {
		return err
	}
	return b.Send(context.Background(), chat, "Alerts connected ✅\nFieldline errors will show up here. Restart the server to start sending.")
}
