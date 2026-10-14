package services

import (
	"context"
	"errors"
	"fmt"
	"github.com/KubeOrch/core/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"sync"
	"time"
)

var ErrLegacyAlertRetired = errors.New("global alert execution retired; use workspace Observe alerts")

type AlertService struct{ channels *NotificationChannelService }

var alertServiceInstance *AlertService
var alertServiceOnce sync.Once

func NewAlertService() *AlertService {
	return &AlertService{channels: newConfiguredNotificationChannels()}
}
func GetAlertService() *AlertService {
	alertServiceOnce.Do(func() { alertServiceInstance = NewAlertService() })
	return alertServiceInstance
}
func (s *AlertService) NotificationChannels() *NotificationChannelService { return s.channels }
func (*AlertService) CreateRule(ctx context.Context, rule *models.AlertRule) error {
	return ErrLegacyAlertRetired
}
func (*AlertService) GetRule(ctx context.Context, id primitive.ObjectID) (*models.AlertRule, error) {
	return nil, ErrLegacyAlertRetired
}
func (*AlertService) ListRules(ctx context.Context, userID primitive.ObjectID, ruleType, severity string, enabled *bool) ([]models.AlertRule, error) {
	return nil, ErrLegacyAlertRetired
}
func (*AlertService) UpdateRule(ctx context.Context, rule *models.AlertRule) error {
	return ErrLegacyAlertRetired
}
func (*AlertService) DeleteRule(ctx context.Context, id primitive.ObjectID) error {
	return ErrLegacyAlertRetired
}
func (*AlertService) ToggleRule(ctx context.Context, id primitive.ObjectID, enabled bool) error {
	return ErrLegacyAlertRetired
}
func (*AlertService) EnableTemplate(ctx context.Context, userID primitive.ObjectID, templateID string, clusterIDs, workflowIDs, namespaces []string) (*models.AlertRule, error) {
	return nil, ErrLegacyAlertRetired
}
func (*AlertService) GetOverviewStats(ctx context.Context, userID primitive.ObjectID) (map[string]interface{}, error) {
	return nil, ErrLegacyAlertRetired
}
func (*AlertService) ListEvents(ctx context.Context, userID primitive.ObjectID, severity, status, ruleType string, page, limit int) ([]models.AlertEvent, int64, error) {
	return nil, 0, ErrLegacyAlertRetired
}
func (*AlertService) AcknowledgeEvent(ctx context.Context, eventID, userID primitive.ObjectID) error {
	return ErrLegacyAlertRetired
}
func (*AlertService) ResolveEvent(ctx context.Context, eventID, userID primitive.ObjectID) error {
	return ErrLegacyAlertRetired
}
func (*AlertService) FireAlert(ctx context.Context, rule *models.AlertRule, message string, details map[string]interface{}) error {
	return ErrLegacyAlertRetired
}
func (*AlertService) ResolveAlertsByRule(ctx context.Context, rule *models.AlertRule) error {
	return ErrLegacyAlertRetired
}
func (s *AlertService) sendWebhook(ctx context.Context, channel *models.NotificationChannel, payload map[string]interface{}) error {
	endpoint, _ := channel.Config["url"].(string)
	var rawHeaders map[string]interface{}
	if value, ok := channel.Config["headers"].(map[string]interface{}); ok {
		rawHeaders = value
	}
	headers, err := notificationHeaders(rawHeaders)
	if err != nil {
		return ErrChannelDelivery
	}
	return notificationPostJSON(ctx, endpoint, payload, headers)
}

// dispatchToChannel routes the alert event to the appropriate sender based on channel type
func (s *AlertService) dispatchToChannel(ctx context.Context, channel *models.NotificationChannel, event *models.AlertEvent) error {
	switch channel.Type {
	case models.NotifChannelSlack:
		return s.sendSlack(ctx, channel, event)
	case models.NotifChannelDiscord:
		return s.sendDiscord(ctx, channel, event)
	case models.NotifChannelTelegram:
		return s.sendTelegram(ctx, channel, event)
	case models.NotifChannelPagerDuty:
		return s.sendPagerDuty(ctx, channel, event)
	case models.NotifChannelTeams:
		return s.sendTeams(ctx, channel, event)
	case models.NotifChannelWebhook:
		payload := map[string]interface{}{
			"type":     "alert",
			"severity": string(event.Severity),
			"ruleName": event.RuleName,
			"ruleType": string(event.RuleType),
			"message":  event.Message,
			"details":  event.Details,
			"firedAt":  event.FiredAt.Format(time.RFC3339),
		}
		if !event.ID.IsZero() {
			payload["eventId"] = event.ID.Hex()
		}
		return s.sendWebhook(ctx, channel, payload)
	default:
		return fmt.Errorf("unsupported channel type: %s", channel.Type)
	}
}

// severityColor returns a hex color int for the severity level
func severityColor(severity models.AlertSeverity) int {
	switch severity {
	case models.AlertSeverityCritical:
		return 0xED4245
	case models.AlertSeverityWarning:
		return 0xFEE75C
	default:
		return 0x5865F2
	}
}

// severityColorHex returns a hex color string for Slack
func severityColorHex(severity models.AlertSeverity) string {
	switch severity {
	case models.AlertSeverityCritical:
		return "#ED4245"
	case models.AlertSeverityWarning:
		return "#FEE75C"
	default:
		return "#5865F2"
	}
}

// sendSlack sends a Block Kit formatted message to a Slack incoming webhook
func (s *AlertService) sendSlack(ctx context.Context, channel *models.NotificationChannel, event *models.AlertEvent) error {
	webhookURL, ok := channel.Config["webhook_url"].(string)
	if !ok || webhookURL == "" {
		return fmt.Errorf("slack webhook_url not configured")
	}

	payload := map[string]interface{}{
		"attachments": []map[string]interface{}{
			{
				"color": severityColorHex(event.Severity),
				"blocks": []map[string]interface{}{
					{
						"type": "section",
						"text": map[string]interface{}{
							"type": "mrkdwn",
							"text": fmt.Sprintf("*%s*\n%s", event.RuleName, event.Message),
						},
					},
					{
						"type": "section",
						"fields": []map[string]interface{}{
							{"type": "mrkdwn", "text": fmt.Sprintf("*Severity:*\n%s", event.Severity)},
							{"type": "mrkdwn", "text": fmt.Sprintf("*Type:*\n%s", event.RuleType)},
							{"type": "mrkdwn", "text": fmt.Sprintf("*Cluster:*\n%s", event.ClusterName)},
							{"type": "mrkdwn", "text": fmt.Sprintf("*Fired At:*\n%s", event.FiredAt.Format(time.RFC3339))},
						},
					},
				},
			},
		},
	}

	return notificationPostJSON(ctx, webhookURL, payload, nil)
}

// sendDiscord sends an embed message to a Discord webhook
func (s *AlertService) sendDiscord(ctx context.Context, channel *models.NotificationChannel, event *models.AlertEvent) error {
	webhookURL, ok := channel.Config["webhook_url"].(string)
	if !ok || webhookURL == "" {
		return fmt.Errorf("discord webhook_url not configured")
	}

	fields := []map[string]interface{}{
		{"name": "Severity", "value": string(event.Severity), "inline": true},
		{"name": "Type", "value": string(event.RuleType), "inline": true},
	}
	if event.ClusterName != "" {
		fields = append(fields, map[string]interface{}{"name": "Cluster", "value": event.ClusterName, "inline": true})
	}

	payload := map[string]interface{}{
		"embeds": []map[string]interface{}{
			{
				"title":       event.RuleName,
				"description": event.Message,
				"color":       severityColor(event.Severity),
				"fields":      fields,
				"timestamp":   event.FiredAt.Format(time.RFC3339),
				"footer":      map[string]interface{}{"text": "KubeOrch Alert"},
			},
		},
	}

	return notificationPostJSON(ctx, webhookURL, payload, nil)
}

// sendTelegram sends an HTML-formatted message via the Telegram Bot API
func (s *AlertService) sendTelegram(ctx context.Context, channel *models.NotificationChannel, event *models.AlertEvent) error {
	botToken, ok := channel.Config["bot_token"].(string)
	if !ok || botToken == "" {
		return fmt.Errorf("telegram bot_token not configured")
	}
	chatID, ok := channel.Config["chat_id"].(string)
	if !ok || chatID == "" {
		return fmt.Errorf("telegram chat_id not configured")
	}

	text := fmt.Sprintf(
		"<b>%s</b> [%s]\n\n%s\n\n<b>Type:</b> %s\n<b>Cluster:</b> %s\n<b>Fired:</b> %s",
		event.RuleName,
		event.Severity,
		event.Message,
		event.RuleType,
		event.ClusterName,
		event.FiredAt.Format(time.RFC3339),
	)

	url := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", botToken)
	payload := map[string]interface{}{
		"chat_id":    chatID,
		"text":       text,
		"parse_mode": "HTML",
	}

	return notificationPostJSON(ctx, url, payload, nil)
}

// sendPagerDuty sends an event to PagerDuty Events API v2
func (s *AlertService) sendPagerDuty(ctx context.Context, channel *models.NotificationChannel, event *models.AlertEvent) error {
	routingKey, ok := channel.Config["routing_key"].(string)
	if !ok || routingKey == "" {
		return fmt.Errorf("pagerduty routing_key not configured")
	}

	pdSeverity := "warning"
	switch event.Severity {
	case models.AlertSeverityCritical:
		pdSeverity = "critical"
	case models.AlertSeverityWarning:
		pdSeverity = "warning"
	case models.AlertSeverityInfo:
		pdSeverity = "info"
	}

	dedupKey := fmt.Sprintf("kubeorch-%s-%s", event.RuleName, string(event.RuleType))
	if !event.RuleID.IsZero() {
		dedupKey = fmt.Sprintf("kubeorch-%s", event.RuleID.Hex())
	}

	payload := map[string]interface{}{
		"routing_key":  routingKey,
		"event_action": "trigger",
		"dedup_key":    dedupKey,
		"payload": map[string]interface{}{
			"summary":  fmt.Sprintf("[KubeOrch] %s: %s", event.RuleName, event.Message),
			"severity": pdSeverity,
			"source":   "kubeorch",
			"group":    string(event.RuleType),
			"custom_details": map[string]interface{}{
				"rule_name":    event.RuleName,
				"rule_type":    string(event.RuleType),
				"cluster_name": event.ClusterName,
				"message":      event.Message,
				"fired_at":     event.FiredAt.Format(time.RFC3339),
			},
		},
	}

	return notificationPostJSON(ctx, "https://events.pagerduty.com/v2/enqueue", payload, nil)
}

// sendTeams sends an Adaptive Card to a Microsoft Teams webhook
func (s *AlertService) sendTeams(ctx context.Context, channel *models.NotificationChannel, event *models.AlertEvent) error {
	webhookURL, ok := channel.Config["webhook_url"].(string)
	if !ok || webhookURL == "" {
		return fmt.Errorf("teams webhook_url not configured")
	}

	payload := map[string]interface{}{
		"type": "message",
		"attachments": []map[string]interface{}{
			{
				"contentType": "application/vnd.microsoft.card.adaptive",
				"content": map[string]interface{}{
					"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
					"type":    "AdaptiveCard",
					"version": "1.4",
					"body": []map[string]interface{}{
						{
							"type":   "TextBlock",
							"text":   event.RuleName,
							"size":   "Large",
							"weight": "Bolder",
							"color":  "Attention",
						},
						{
							"type": "TextBlock",
							"text": event.Message,
							"wrap": true,
						},
						{
							"type": "FactSet",
							"facts": []map[string]interface{}{
								{"title": "Severity", "value": string(event.Severity)},
								{"title": "Type", "value": string(event.RuleType)},
								{"title": "Cluster", "value": event.ClusterName},
								{"title": "Fired At", "value": event.FiredAt.Format(time.RFC3339)},
							},
						},
					},
				},
			},
		},
	}

	return notificationPostJSON(ctx, webhookURL, payload, nil)
}
