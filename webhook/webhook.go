// Package webhook sends chat notifications through incoming webhooks.
//
// Every service implements Notifier, so callers can depend on the interface and
// swap services freely:
//
//	NewDiscord     Discord channel webhook (custom name and avatar)
//	NewSlack       Slack incoming webhook, also Mattermost and Rocket.Chat (custom name and icon)
//	NewTeams       Microsoft Teams Workflows webhook
//	NewGoogleChat  Google Chat space webhook
//	NewGeneric     any other endpoint that takes a JSON POST (ntfy, custom services)
//
// Services that let a webhook change the sender's name or picture return a
// concrete type with builder methods for it (Discord, Slack); the others return
// a plain Notifier, so an unsupported option cannot be set by mistake.
//
// Basic usage:
//
//	d, err := webhook.NewDiscord(os.Getenv("DISCORD_WEBHOOK_URL"))
//	if err != nil {
//		return err
//	}
//	d.WithUsername("Deploy Bot").WithAvatarURL("https://example.com/bot.png")
//	err = d.Notify(ctx, webhook.Message{Title: "Deploy", Text: "v1.2.0 is live"})
//
// Webhook URLs are secrets: constructors reject non-https URLs (except http on
// localhost, for tests), and errors never contain the URL. Each request times out
// after 10 seconds; pass a context with a deadline for a shorter limit.
package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Message is a chat notification. Text is required; Title is optional and is
// shown in bold above the text (as a heading in Teams).
type Message struct {
	Title string
	Text  string
}

// Notifier sends a Message to a chat service. A non-2xx response is returned
// as an error carrying the status code and the start of the response body.
type Notifier interface {
	Notify(ctx context.Context, m Message) error
}

// BodyFunc builds the JSON payload (marshalled with encoding/json) for a Message.
type BodyFunc func(Message) any

type notifier struct {
	url    string
	body   BodyFunc
	client *http.Client
}

var defaultClient = &http.Client{Timeout: 10 * time.Second}

// NewGeneric returns a Notifier that POSTs body(m) as JSON to webhookURL.
// Use it for services without a dedicated constructor (e.g. ntfy, custom endpoints).
func NewGeneric(webhookURL string, body BodyFunc) (Notifier, error) {
	if body == nil {
		return nil, errors.New("webhook: nil body func")
	}
	u, err := url.Parse(webhookURL)
	if err != nil || u.Host == "" {
		return nil, errors.New("webhook: invalid URL")
	}
	// The URL is a secret: plain http would leak it, except to a local test server.
	secure := u.Scheme == "https" || (u.Scheme == "http" && isLocal(u.Hostname()))
	if !secure {
		return nil, errors.New("webhook: URL must use https")
	}
	return &notifier{url: webhookURL, body: body, client: defaultClient}, nil
}

func isLocal(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// Discord sends messages to a Discord channel webhook.
// Configure it with the With* methods before calling Notify concurrently.
type Discord struct {
	Notifier
	username, avatarURL string
}

// NewDiscord returns a Discord notifier for a channel webhook URL.
// Discord rejects message content over 2000 characters.
func NewDiscord(webhookURL string) (*Discord, error) {
	d := &Discord{}
	n, err := NewGeneric(webhookURL, func(m Message) any {
		return struct {
			Content   string `json:"content"`
			Username  string `json:"username,omitempty"`
			AvatarURL string `json:"avatar_url,omitempty"`
		}{join(m, "**"), d.username, d.avatarURL}
	})
	if err != nil {
		return nil, err
	}
	d.Notifier = n
	return d, nil
}

// WithUsername overrides the webhook's default display name.
func (d *Discord) WithUsername(name string) *Discord {
	d.username = name
	return d
}

// WithAvatarURL overrides the webhook's default avatar. Use a PNG, JPG or GIF
// URL; Discord does not render SVG.
func (d *Discord) WithAvatarURL(avatarURL string) *Discord {
	d.avatarURL = avatarURL
	return d
}

// Slack sends messages to a Slack incoming webhook. Mattermost and Rocket.Chat
// accept the same payload. Configure it with the With* methods before calling
// Notify concurrently.
type Slack struct {
	Notifier
	username, iconURL string
}

// NewSlack returns a Slack notifier for an incoming webhook URL.
func NewSlack(webhookURL string) (*Slack, error) {
	s := &Slack{}
	n, err := NewGeneric(webhookURL, func(m Message) any {
		return struct {
			Text     string `json:"text"`
			Username string `json:"username,omitempty"`
			IconURL  string `json:"icon_url,omitempty"`
		}{join(m, "*"), s.username, s.iconURL}
	})
	if err != nil {
		return nil, err
	}
	s.Notifier = n
	return s, nil
}

// WithUsername overrides the sender name. Slack honors it only on legacy
// webhooks; webhooks created by a Slack app always use the app's name.
// Mattermost and Rocket.Chat honor it when the server allows overrides.
func (s *Slack) WithUsername(name string) *Slack {
	s.username = name
	return s
}

// WithIconURL overrides the sender icon, with the same limits as WithUsername.
func (s *Slack) WithIconURL(iconURL string) *Slack {
	s.iconURL = iconURL
	return s
}

// NewGoogleChat returns a Notifier for a Google Chat space webhook.
// The sender name and avatar are set by the webhook in Google Chat.
func NewGoogleChat(webhookURL string) (Notifier, error) {
	return NewGeneric(webhookURL, func(m Message) any {
		return map[string]string{"text": join(m, "*")}
	})
}

// NewTeams returns a Notifier for a Microsoft Teams Workflows webhook
// ("Post to a channel when a webhook request is received"); legacy Office 365
// connector URLs are retired. The message is sent as an Adaptive Card, and the
// sender identity is set by the workflow.
func NewTeams(webhookURL string) (Notifier, error) {
	return NewGeneric(webhookURL, func(m Message) any {
		var blocks []map[string]any
		if m.Title != "" {
			blocks = append(blocks, map[string]any{"type": "TextBlock", "text": m.Title, "weight": "Bolder", "size": "Medium", "wrap": true})
		}
		blocks = append(blocks, map[string]any{"type": "TextBlock", "text": m.Text, "wrap": true})
		return map[string]any{
			"type": "message",
			"attachments": []map[string]any{{
				"contentType": "application/vnd.microsoft.card.adaptive",
				"content": map[string]any{
					"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
					"type":    "AdaptiveCard",
					"version": "1.4",
					"body":    blocks,
				},
			}},
		}
	})
}

// join renders the title in bold (with the service's bold marker) above the text.
func join(m Message, bold string) string {
	if m.Title == "" {
		return m.Text
	}
	return bold + m.Title + bold + "\n" + m.Text
}

// Notify sends m. Errors never include the webhook URL, which is a secret.
func (n *notifier) Notify(ctx context.Context, m Message) error {
	payload, err := json.Marshal(n.body(m))
	if err != nil {
		return fmt.Errorf("webhook: encode payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.url, bytes.NewReader(payload))
	if err != nil {
		return errors.New("webhook: build request")
	}
	req.Header.Set("Content-Type", "application/json")

	res, err := n.client.Do(req)
	if err != nil {
		// *url.Error embeds the URL; unwrap to keep only the cause.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return fmt.Errorf("webhook: send: %w", err)
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode < 200 || res.StatusCode > 299 {
		snippet, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("webhook: unexpected status %d: %s", res.StatusCode, bytes.TrimSpace(snippet))
	}
	_, _ = io.Copy(io.Discard, res.Body) // drain so the connection is reused
	return nil
}
