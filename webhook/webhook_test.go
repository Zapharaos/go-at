package webhook

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// capture starts a server that records the last request body and replies with status.
func capture(t *testing.T, status int) (*httptest.Server, *[]byte) {
	t.Helper()
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(status)
		_, _ = w.Write([]byte("server says no"))
	}))
	t.Cleanup(srv.Close)
	return srv, &body
}

// asNotifier adapts a typed constructor so constructors can share one table.
func asNotifier[T Notifier](f func(string) (T, error)) func(string) (Notifier, error) {
	return func(u string) (Notifier, error) { return f(u) }
}

func TestProviders_Payload(t *testing.T) {
	msg := Message{Title: "Deploy", Text: "v1.2.0 is live"}
	tests := []struct {
		name string
		new  func(string) (Notifier, error)
		want string
	}{
		{"discord", asNotifier(NewDiscord), `{"content":"**Deploy**\nv1.2.0 is live"}`},
		{"slack", asNotifier(NewSlack), `{"text":"*Deploy*\nv1.2.0 is live"}`},
		{"googlechat", NewGoogleChat, `{"text":"*Deploy*\nv1.2.0 is live"}`},
		{"teams", NewTeams, `{"type":"message","attachments":[{"contentType":"application/vnd.microsoft.card.adaptive","content":{"$schema":"http://adaptivecards.io/schemas/adaptive-card.json","type":"AdaptiveCard","version":"1.4","body":[{"type":"TextBlock","text":"Deploy","weight":"Bolder","size":"Medium","wrap":true},{"type":"TextBlock","text":"v1.2.0 is live","wrap":true}]}}]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, body := capture(t, http.StatusNoContent)
			n, err := tt.new(srv.URL)
			require.NoError(t, err)
			require.NoError(t, n.Notify(context.Background(), msg))
			assert.JSONEq(t, tt.want, string(*body))
		})
	}
}

func TestNotify_NoTitle(t *testing.T) {
	srv, body := capture(t, http.StatusOK)
	n, err := NewSlack(srv.URL)
	require.NoError(t, err)
	require.NoError(t, n.Notify(context.Background(), Message{Text: "hi"}))
	assert.JSONEq(t, `{"text":"hi"}`, string(*body))
}

func TestNewGeneric(t *testing.T) {
	srv, body := capture(t, http.StatusOK)
	n, err := NewGeneric(srv.URL, func(m Message) any { return map[string]string{"msg": m.Text} })
	require.NoError(t, err)
	require.NoError(t, n.Notify(context.Background(), Message{Text: "hi"}))
	assert.JSONEq(t, `{"msg":"hi"}`, string(*body))

	_, err = NewGeneric(srv.URL, nil)
	assert.Error(t, err)
}

func TestNew_InvalidURL(t *testing.T) {
	for _, u := range []string{"", "not a url", "http://example.com/hook", "ftp://example.com/hook", "/relative"} {
		_, err := NewDiscord(u)
		assert.Error(t, err, u)
	}
	_, err := NewDiscord("https://discord.com/api/webhooks/1/abc")
	assert.NoError(t, err)
}

func TestNotify_ErrorStatus(t *testing.T) {
	srv, _ := capture(t, http.StatusBadRequest)
	n, err := NewDiscord(srv.URL)
	require.NoError(t, err)
	err = n.Notify(context.Background(), Message{Text: "hi"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "400")
	assert.Contains(t, err.Error(), "server says no")
}

func TestNotify_ErrorHidesURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	}))
	defer srv.Close()
	secretURL := srv.URL + "/secret-token"
	n, err := NewDiscord(secretURL)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err = n.Notify(ctx, Message{Text: "hi"})
	require.Error(t, err)
	assert.False(t, strings.Contains(err.Error(), "secret-token"), err.Error())
}

func TestIdentity(t *testing.T) {
	msg := Message{Text: "hi"}

	t.Run("discord", func(t *testing.T) {
		srv, body := capture(t, http.StatusOK)
		d, err := NewDiscord(srv.URL)
		require.NoError(t, err)
		require.NoError(t, d.WithUsername("Bot").WithAvatarURL("https://example.com/a.png").Notify(context.Background(), msg))
		assert.JSONEq(t, `{"content":"hi","username":"Bot","avatar_url":"https://example.com/a.png"}`, string(*body))
	})

	t.Run("slack", func(t *testing.T) {
		srv, body := capture(t, http.StatusOK)
		s, err := NewSlack(srv.URL)
		require.NoError(t, err)
		require.NoError(t, s.WithUsername("Bot").WithIconURL("https://example.com/a.png").Notify(context.Background(), msg))
		assert.JSONEq(t, `{"text":"hi","username":"Bot","icon_url":"https://example.com/a.png"}`, string(*body))
	})
}

// TestDiscord_Live posts to a real Discord channel. It runs only when
// GOAT_DISCORD_WEBHOOK_URL is set, so CI and plain `go test` skip it.
func TestDiscord_Live(t *testing.T) {
	url := os.Getenv("GOAT_DISCORD_WEBHOOK_URL")
	if url == "" {
		t.Skip("GOAT_DISCORD_WEBHOOK_URL not set")
	}
	d, err := NewDiscord(url)
	require.NoError(t, err)
	d.WithUsername("go-at test bot").WithAvatarURL("https://avatars.githubusercontent.com/u/4314092")
	require.NoError(t, d.Notify(context.Background(), Message{
		Title: "go-at live test",
		Text:  "Sent by TestDiscord_Live",
	}))
}
