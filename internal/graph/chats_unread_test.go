package graph

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/agmonetti/lazyteams/internal/auth"
)

func TestGetConsumptionHorizon(t *testing.T) {
	selfID := "user-self-123"
	msgType := "RichText/Html"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if strings.HasSuffix(r.URL.Path, "/users/ME/conversations/conv-1") {
			resp := map[string]any{
				"properties": map[string]any{"consumptionhorizon": "2000;2000;2000"},
				"lastMessage": map[string]any{
					"id":          "5000",
					"messagetype": msgType,
					"from":        "https://x/v1/users/ME/contacts/8:orgid:user-other-456",
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}

		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client := NewClient(&auth.CredentialSet{Web: auth.Credential{Token: "test-token"}})
	client.SelfID = selfID
	client.HTTPClient = server.Client()

	origTransport := client.HTTPClient.Transport
	client.HTTPClient.Transport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		req.URL.Scheme = "http"
		req.URL.Host = server.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(req)
	})
	defer func() {
		client.HTTPClient.Transport = origTransport
	}()

	res, err := client.GetConsumptionHorizon("conv-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.LastReadTs != 2000 {
		t.Errorf("expected LastReadTs 2000, got %d", res.LastReadTs)
	}
	if res.LastMessageTs != 5000 || res.LastMessageFromSelf {
		t.Errorf("expected LastMessageTs 5000 from other, got %d fromSelf=%v", res.LastMessageTs, res.LastMessageFromSelf)
	}

	// System events (rename, member change) must not count as a new message.
	msgType = "ThreadActivity/AddMember"
	if res, err = client.GetConsumptionHorizon("conv-1"); err != nil || res.LastMessageTs != 0 {
		t.Errorf("ThreadActivity last message: got LastMessageTs %d err %v, want 0", res.LastMessageTs, err)
	}
}

func TestParseArrivalTime(t *testing.T) {
	t.Run("RFC3339Nano with fractional seconds", func(t *testing.T) {
		raw := "2026-08-31T15:24:00.1234567Z"
		tm := parseArrivalTime(raw, "0")
		if tm.IsZero() || tm.Year() != 2026 {
			t.Errorf("failed to parse RFC3339Nano timestamp: %v", tm)
		}
	})

	t.Run("RFC3339 standard", func(t *testing.T) {
		raw := "2026-08-31T15:24:00Z"
		tm := parseArrivalTime(raw, "0")
		if tm.IsZero() || tm.Year() != 2026 {
			t.Errorf("failed to parse standard RFC3339 timestamp: %v", tm)
		}
	})

	t.Run("fallback to numeric ID timestamp", func(t *testing.T) {
		id := "1725128640000"
		tm := parseArrivalTime("", id)
		if tm.UnixMilli() != 1725128640000 {
			t.Errorf("expected %d, got %d", 1725128640000, tm.UnixMilli())
		}
	})
}

type roundTripperFunc func(req *http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}
