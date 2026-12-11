package graph

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

type NotificationItem struct {
	ID            string
	ActivityType  string
	Subtype       string
	SenderName    string
	Preview       string
	Timestamp     time.Time
	IsRead        bool
	SourceThread  string
	SequenceID    string
	SourceRootMsg string // root post's message ID (sourceReplyChainId, falling back to sourceMessageId); "" if unknown
}

type activityResponse struct {
	Messages []struct {
		ID          string `json:"id"`
		SequenceID  int64  `json:"sequenceId"`
		Composetime string `json:"composetime"`
		Properties  struct {
			Activity *struct {
				ActivityType            string          `json:"activityType"`
				ActivitySubtype         string          `json:"activitySubtype"`
				SourceUserImDisplayName string          `json:"sourceUserImDisplayName"`
				MessagePreview          string          `json:"messagePreview"`
				SourceThreadId          string          `json:"sourceThreadId"`
				SourceReplyChainId      json.RawMessage `json:"sourceReplyChainId"`
				SourceMessageId         json.RawMessage `json:"sourceMessageId"`
			} `json:"activity"`
			IsRead json.RawMessage `json:"isread"`
		} `json:"properties"`
	} `json:"messages"`
	Metadata struct {
		BackwardLink string `json:"backwardLink"`
	} `json:"_metadata"`
}

const (
	notifConvURL  = "https://teams.microsoft.com/api/chatsvc/amer/v1/users/ME/conversations/48:notifications/messages?startTime=0&pageSize=20&view=msnp24Equivalent&targetType=Passport"
	notifMaxPages = 5
)

func (c *Client) FetchNotifications() ([]NotificationItem, error) {
	credentials := c.Credentials()
	if credentials.Notif.Token == "" {
		return nil, fmt.Errorf("TEAMS_NOTIF_TOKEN not configured")
	}

	items := make([]NotificationItem, 0, 20)
	seen := make(map[string]struct{})
	urlStr := notifConvURL

	for page := 0; page < notifMaxPages && urlStr != ""; page++ {
		if err := validateMicrosoftURL(urlStr); err != nil {
			return nil, err
		}

		req, err := http.NewRequest("GET", urlStr, nil)
		if err != nil {
			return nil, fmt.Errorf("error creating request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+credentials.Notif.Token)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-Ms-Client-Type", "web")

		resp, err := c.HTTPClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("network error: %w", err)
		}

		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("error reading response: %w", readErr)
		}
		if resp.StatusCode == 401 {
			return nil, fmt.Errorf("TEAMS_NOTIF_TOKEN expired (401)")
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return nil, fmt.Errorf("chatsvc error %d", resp.StatusCode)
		}

		var raw activityResponse
		if err := json.Unmarshal(body, &raw); err != nil {
			return nil, fmt.Errorf("error parsing JSON: %w", err)
		}

		for _, msg := range raw.Messages {
			if msg.Properties.Activity == nil {
				continue
			}
			if _, ok := seen[msg.ID]; ok {
				continue
			}
			seen[msg.ID] = struct{}{}

			act := msg.Properties.Activity

			// Assignments go to Workspace 4 (Education Assignments), not 3
			if act.ActivitySubtype == "assignmentPublishedNotification" ||
				act.ActivitySubtype == "assignmentDueDateNotification" {
				continue
			}

			preview := strings.TrimSpace(cleanHTML(act.MessagePreview))

			// Chat (DM/group) notifications have no reply-chain threading, but
			// were observed always carrying sourceMessageId too (equal to
			// sourceReplyChainId when present). Falling back to it keeps the
			// "go to exact message" jump working if a payload ever omits
			// sourceReplyChainId.
			rootMsg := parseActivityID(act.SourceReplyChainId)
			if rootMsg == "" {
				rootMsg = parseActivityID(act.SourceMessageId)
			}

			// Parse isread (can be bool or string)
			isRead := false
			if raw := msg.Properties.IsRead; len(raw) > 0 {
				var b bool
				if err := json.Unmarshal(raw, &b); err == nil {
					isRead = b
				} else {
					var s string
					if err := json.Unmarshal(raw, &s); err == nil {
						isRead = strings.EqualFold(s, "true")
					}
				}
			}

			items = append(items, NotificationItem{
				ID:            msg.ID,
				SequenceID:    fmt.Sprintf("%d", msg.SequenceID),
				ActivityType:  act.ActivityType,
				Subtype:       act.ActivitySubtype,
				SenderName:    act.SourceUserImDisplayName,
				Preview:       preview,
				Timestamp:     parseArrivalTime(msg.Composetime, msg.ID),
				SourceThread:  act.SourceThreadId,
				SourceRootMsg: rootMsg,
				IsRead:        isRead,
			})
		}

		nextURL := raw.Metadata.BackwardLink
		if nextURL == urlStr {
			break
		}
		urlStr = nextURL
	}

	sort.SliceStable(items, func(i, j int) bool {
		return items[i].Timestamp.After(items[j].Timestamp)
	})
	return items, nil
}

func (c *Client) MarkNotificationRead(msgID string) error {
	credentials := c.Credentials()
	url := fmt.Sprintf("https://teams.microsoft.com/api/chatsvc/amer/v1/users/ME/conversations/48:notifications/messages/%s/properties?name=isread", msgID)
	body := strings.NewReader(`{"isread":"true"}`)
	req, err := http.NewRequest("PUT", url, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+credentials.Notif.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Ms-Client-Type", "web")
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("mark read error %d", resp.StatusCode)
	}
	return nil
}

// ActivityTypeLabel picks a short tag for a notification based on
// activityType ("reply", "mention", "reaction", ...). activitySubtype is
// only a refinement (which reaction emoji, which mention kind) and is empty
// for plain replies, so it isn't a usable key here.
// parseActivityID reads a message ID that may arrive as a JSON number or a
// string. Anything else (null, "", objects) yields "" instead of failing the
// whole notifications page decode.
func parseActivityID(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		return n.String()
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	return ""
}

func ActivityTypeLabel(activityType string) string {
	switch activityType {
	case "reply", "replyToReply":
		return "[REPLY]  "
	case "mention":
		return "[@]      "
	case "reaction", "reactionInChat":
		return "[👍]     "
	case "channelMessage":
		return "[MSG]    "
	default:
		return "[NOTIF]  "
	}
}
