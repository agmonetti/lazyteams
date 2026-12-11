package graph

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/agmonetti/lazyteams/internal/auth"
)

type activityPageTransport struct {
	pages    map[string]string
	requests []*http.Request
}

func (t *activityPageTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.requests = append(t.requests, req)
	page := req.URL.Query().Get("page")
	body, ok := t.pages[page]
	if !ok {
		body = t.pages["first"]
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
		Request:    req,
	}, nil
}

func TestFetchNotificationsFollowsPagesAndKeepsReadActivity(t *testing.T) {
	transport := &activityPageTransport{pages: map[string]string{
		"first": `{
			"messages": [{
				"id": "new",
				"sequenceId": 20,
				"composetime": "2026-09-15T10:00:00Z",
				"properties": {
					"activity": {
						"activityType": "like",
						"activitySubtype": "like",
						"sourceUserImDisplayName": "Ada",
						"messagePreview": "<p>New reaction</p>",
						"sourceThreadId": "thread-new"
					},
					"isread": "true"
				}
			}],
			"_metadata": {
				"backwardLink": "https://teams.microsoft.com/api/chatsvc/amer/v1/users/ME/conversations/48:notifications/messages?page=2"
			}
		}`,
		"2": `{
			"messages": [
				{
					"id": "new",
					"sequenceId": 20,
					"composetime": "2026-09-15T10:00:00Z",
					"properties": {"activity": {"activitySubtype": "like"}, "isread": true}
				},
				{
					"id": "old",
					"sequenceId": 10,
					"composetime": "2026-09-15T09:00:00Z",
					"properties": {
						"activity": {
							"activityType": "mention",
							"activitySubtype": "mention",
							"sourceUserImDisplayName": "Bea",
							"messagePreview": "<p>Older mention</p>"
						},
						"isread": false
					}
				}
			]
		}`,
	}}
	client := NewClient(&auth.CredentialSet{Notif: auth.Credential{Token: "notif-token"}})
	client.HTTPClient = &http.Client{Transport: transport}

	items, err := client.FetchNotifications()
	if err != nil {
		t.Fatalf("FetchNotifications() error = %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("FetchNotifications() returned %d items, want 2", len(items))
	}
	if items[0].ID != "new" || items[1].ID != "old" {
		t.Fatalf("notifications order = [%s, %s], want [new, old]", items[0].ID, items[1].ID)
	}
	if !items[0].IsRead {
		t.Error("read Activity notification was not preserved")
	}
	if items[0].Preview != "New reaction" {
		t.Errorf("preview = %q, want %q", items[0].Preview, "New reaction")
	}
	if len(transport.requests) != 2 {
		t.Fatalf("request count = %d, want 2", len(transport.requests))
	}
	for _, req := range transport.requests {
		if req.Header.Get("Authorization") != "Bearer notif-token" {
			t.Error("notification request did not carry the notification token")
		}
	}
}

func TestFetchNotificationsParsesSourceRootMsgFromReplyChainId(t *testing.T) {
	transport := &activityPageTransport{pages: map[string]string{
		"first": `{
			"messages": [{
				"id": "1796266774953",
				"sequenceId": 20,
				"composetime": "2026-12-03T02:59:34Z",
				"properties": {
					"activity": {
						"activityType": "reply",
						"sourceUserImDisplayName": "Roberto",
						"messagePreview": "Pronto.",
						"sourceThreadId": "19:4567e869040f4628aefe018d4e3ac757@thread.skype",
						"sourceReplyChainId": 1796230671421
					},
					"isread": "true"
				}
			}]
		}`,
	}}
	client := NewClient(&auth.CredentialSet{Notif: auth.Credential{Token: "notif-token"}})
	client.HTTPClient = &http.Client{Transport: transport}

	items, err := client.FetchNotifications()
	if err != nil {
		t.Fatalf("FetchNotifications() error = %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("FetchNotifications() returned %d items, want 1", len(items))
	}
	if items[0].SourceRootMsg != "1796230671421" {
		t.Errorf("SourceRootMsg = %q, want %q", items[0].SourceRootMsg, "1796230671421")
	}
}

func TestFetchNotificationsFallsBackToSourceMessageIdWhenReplyChainIdMissing(t *testing.T) {
	// Real chat (DM/group) notifications were observed always carrying both
	// sourceReplyChainId and sourceMessageId (equal, since chats have no
	// reply-chain threading). This guards the case where a payload only has
	// sourceMessageId, so the "go to exact message" jump still has a target.
	transport := &activityPageTransport{pages: map[string]string{
		"first": `{
			"messages": [{
				"id": "1796757521287",
				"sequenceId": 20,
				"composetime": "2026-12-08T19:18:41Z",
				"properties": {
					"activity": {
						"activityType": "mention",
						"activitySubtype": "person",
						"sourceUserImDisplayName": "Elaine",
						"messagePreview": "Daniel Resende",
						"sourceThreadId": "19:64aee168384342618036da1e8ef1d340@thread.skype",
						"sourceMessageId": 1796757521287
					},
					"isread": false
				}
			}]
		}`,
	}}
	client := NewClient(&auth.CredentialSet{Notif: auth.Credential{Token: "notif-token"}})
	client.HTTPClient = &http.Client{Transport: transport}

	items, err := client.FetchNotifications()
	if err != nil {
		t.Fatalf("FetchNotifications() error = %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("FetchNotifications() returned %d items, want 1", len(items))
	}
	if items[0].SourceRootMsg != "1796757521287" {
		t.Errorf("SourceRootMsg = %q, want %q (fallback to sourceMessageId)", items[0].SourceRootMsg, "1796757521287")
	}
}

func TestFetchNotificationsRejectsUntrustedBackwardLink(t *testing.T) {
	transport := &activityPageTransport{pages: map[string]string{
		"first": `{"messages": [], "_metadata": {"backwardLink": "https://evil.example/notifications"}}`,
	}}
	client := NewClient(&auth.CredentialSet{Notif: auth.Credential{Token: "notif-token"}})
	client.HTTPClient = &http.Client{Transport: transport}

	if _, err := client.FetchNotifications(); err == nil {
		t.Fatal("FetchNotifications() accepted an untrusted backward link")
	}
	if len(transport.requests) != 1 {
		t.Fatalf("request count = %d, want 1", len(transport.requests))
	}
}

func TestFetchNotificationsToleratesNonNumericSourceIDs(t *testing.T) {
	// An empty or malformed ID must not fail the whole page decode; the
	// notification should still be listed, just without a jump target.
	transport := &activityPageTransport{pages: map[string]string{
		"first": `{
			"messages": [{
				"id": "1796266774953",
				"sequenceId": 20,
				"composetime": "2026-12-03T02:59:34Z",
				"properties": {
					"activity": {
						"activityType": "reply",
						"sourceUserImDisplayName": "Roberto",
						"messagePreview": "Pronto.",
						"sourceThreadId": "19:abc@thread.skype",
						"sourceReplyChainId": "",
						"sourceMessageId": "1796230671421"
					},
					"isread": "true"
				}
			}]
		}`,
	}}
	client := NewClient(&auth.CredentialSet{Notif: auth.Credential{Token: "notif-token"}})
	client.HTTPClient = &http.Client{Transport: transport}

	items, err := client.FetchNotifications()
	if err != nil {
		t.Fatalf("FetchNotifications() error = %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("FetchNotifications() returned %d items, want 1", len(items))
	}
	if items[0].SourceRootMsg != "1796230671421" {
		t.Errorf("SourceRootMsg = %q, want fallback to sourceMessageId", items[0].SourceRootMsg)
	}
}

func TestParseActivityID(t *testing.T) {
	cases := map[string]string{
		``:          "",
		`null`:      "",
		`""`:        "",
		`123`:       "123",
		`"456"`:     "456",
		`{"x":1}`:   "",
		`"abc:def"`: "abc:def",
	}
	for in, want := range cases {
		if got := parseActivityID(json.RawMessage(in)); got != want {
			t.Errorf("parseActivityID(%s) = %q, want %q", in, got, want)
		}
	}
}
