package services

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
)

var notificationToken = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]+$`)
var notificationHeader = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// Operators approve exact origins, including scheme and port, outside tenant
// requests. Explicit approval also permits private/self-hosted receivers.
func notificationOriginPolicy(raw string) (*url.URL, bool, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") || strings.ContainsAny(raw, "\r\n") {
		return nil, false, ErrChannelInvalid
	}
	origin := strings.ToLower(u.Scheme + "://" + u.Host)
	for _, entry := range strings.Split(os.Getenv("NOTIFICATION_ALLOWED_ORIGINS"), ",") {
		approved, e := url.Parse(strings.TrimSpace(entry))
		if e == nil && approved.User == nil && approved.RawQuery == "" && approved.Fragment == "" && (approved.Path == "" || approved.Path == "/") && strings.ToLower(approved.Scheme+"://"+approved.Host) == origin {
			return u, true, nil
		}
	}
	if u.Scheme == "https" && u.Port() == "" {
		switch strings.ToLower(u.Hostname()) {
		case "hooks.slack.com", "discord.com", "discordapp.com", "api.telegram.org", "events.pagerduty.com":
			return u, false, nil
		}
	}
	return nil, false, ErrChannelInvalid
}
func notificationEndpoint(kind models.NotificationChannelType, values map[string]interface{}) (string, error) {
	get := func(key string) string { v, _ := values[key].(string); return v }
	switch kind {
	case models.NotifChannelSlack, models.NotifChannelDiscord, models.NotifChannelTeams:
		return get("webhook_url"), nil
	case models.NotifChannelWebhook:
		return get("url"), nil
	case models.NotifChannelTelegram:
		if !notificationToken.MatchString(get("bot_token")) || strings.TrimSpace(get("chat_id")) == "" {
			return "", ErrChannelInvalid
		}
		return "https://api.telegram.org/bot" + get("bot_token") + "/sendMessage", nil
	case models.NotifChannelPagerDuty:
		if strings.TrimSpace(get("routing_key")) == "" {
			return "", ErrChannelInvalid
		}
		return "https://events.pagerduty.com/v2/enqueue", nil
	default:
		return "", ErrChannelInvalid
	}
}
func notificationHeaders(values map[string]interface{}) (map[string]string, error) {
	result := map[string]string{}
	if values == nil {
		return result, nil
	}
	for key, value := range values {
		text, ok := value.(string)
		lower := strings.ToLower(key)
		if !ok || len(text) > 8192 || strings.ContainsAny(text, "\r\n") || !notificationHeader.MatchString(key) || (lower != "authorization" && !strings.HasPrefix(lower, "x-")) {
			return nil, ErrChannelInvalid
		}
		// Proxy/routing headers cannot alter the approved destination.
		if strings.HasPrefix(lower, "x-forwarded-") || lower == "x-original-url" || lower == "x-rewrite-url" {
			return nil, ErrChannelInvalid
		}
		result[key] = text
	}
	if len(result) > 20 {
		return nil, ErrChannelInvalid
	}
	return result, nil
}
func validateNotificationConfig(kind models.NotificationChannelType, values map[string]interface{}) error {
	allowed := map[string]bool{}
	switch kind {
	case models.NotifChannelSlack, models.NotifChannelDiscord, models.NotifChannelTeams:
		allowed["webhook_url"] = true
	case models.NotifChannelWebhook:
		allowed["url"] = true
		allowed["headers"] = true
	case models.NotifChannelTelegram:
		allowed["bot_token"] = true
		allowed["chat_id"] = true
	case models.NotifChannelPagerDuty:
		allowed["routing_key"] = true
	default:
		return ErrChannelInvalid
	}
	for key, value := range values {
		if !allowed[key] {
			return ErrChannelInvalid
		}
		if key == "headers" {
			headers, ok := value.(map[string]interface{})
			if !ok {
				return ErrChannelInvalid
			}
			if _, err := notificationHeaders(headers); err != nil {
				return err
			}
		} else {
			text, ok := value.(string)
			if !ok || len(text) > 8192 || strings.ContainsAny(text, "\r\n") {
				return ErrChannelInvalid
			}
		}
	}
	endpoint, err := notificationEndpoint(kind, values)
	if err != nil {
		return err
	}
	_, _, err = notificationOriginPolicy(endpoint)
	return err
}

func notificationPostJSON(ctx context.Context, rawURL string, payload interface{}, headers map[string]string) error {
	target, allowPrivate, err := notificationOriginPolicy(rawURL)
	if err != nil {
		return ErrChannelDelivery
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, target.Hostname())
	if err != nil || len(addresses) == 0 {
		return ErrChannelDelivery
	}
	for _, addr := range addresses {
		ip := addr.IP
		if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || (!allowPrivate && (ip.IsPrivate() || ip.IsLoopback() || !ip.IsGlobalUnicast())) {
			return ErrChannelDelivery
		}
	}
	port := target.Port()
	if port == "" {
		if target.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	expected := net.JoinHostPort(target.Hostname(), port)
	transport := &http.Transport{Proxy: nil, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 8 * time.Second, DisableKeepAlives: true, DialContext: func(dialCtx context.Context, network, address string) (net.Conn, error) {
		if address != expected {
			return nil, errors.New("destination rejected")
		}
		// Pin the checked DNS answer. TLS continues to verify the original hostname.
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(dialCtx, network, net.JoinHostPort(addresses[0].IP.String(), port))
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect rejected") }}
	body, err := json.Marshal(payload)
	if err != nil || len(body) > 256*1024 {
		return ErrChannelDelivery
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return ErrChannelDelivery
	}
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	response, err := client.Do(req)
	if err != nil {
		return ErrChannelDelivery
	}
	defer func() { _ = response.Body.Close() }()
	// Discard only a bounded response; provider bodies/URLs never enter errors.
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return ErrChannelDelivery
	}
	return nil
}
