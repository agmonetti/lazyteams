package graph

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/agmonetti/lazyteams/internal/auth"
)

func TestValidateMicrosoftURL(t *testing.T) {
	valid := []string{
		"https://graph.microsoft.com/v1.0/me",
		"https://teams.microsoft.com/api/chatsvc/amer/v1/users/ME/conversations/48:notifications/messages?backwardLink=x",
		"https://assignments.edu.cloud.microsoft/api/v1.0/edu/me/work",
		"https://contoso-my.sharepoint.com/personal/a",
		"https://contoso.sharepoint.com/:b:/r/file.docx",
		"https://graph.microsoft.com",
	}
	for _, u := range valid {
		if err := ValidateMicrosoftURL(u); err != nil {
			t.Errorf("ValidateMicrosoftURL(%q) = %v, want nil", u, err)
		}
	}

	invalid := []string{
		"",
		"http://graph.microsoft.com/v1.0/me", // not https
		"ftp://graph.microsoft.com/file",     // wrong scheme
		"https://evil.example.com/steal",     // non-Microsoft host
		"https://microsoft.com.evil.example.com/x",     // suffix trick
		"https://graph.microsoft.com@evil.example.com", // userinfo trick
		"file:///etc/passwd",                           // local file
		"https://",                                     // no host
	}
	for _, u := range invalid {
		if err := ValidateMicrosoftURL(u); err == nil {
			t.Errorf("ValidateMicrosoftURL(%q) = nil, want error", u)
		}
	}
}

func TestValidateMediaURL(t *testing.T) {
	valid := []string{
		"https://us-api.asm.skype.com/v1/objects/abc/views/imgo",
		"https://media.skypeassets.com/image.png",
		"https://contoso.akamaihd.net/img.png",
		"https://teams.microsoft.com/image.png",
	}
	for _, u := range valid {
		if err := validateMediaURL(u); err != nil {
			t.Errorf("validateMediaURL(%q) = %v, want nil", u, err)
		}
	}

	invalid := []string{
		"https://attacker.example.com/leak.png",
		"http://us-api.asm.skype.com/image.png",
		"https://",
		"javascript:alert(1)",
	}
	for _, u := range invalid {
		if err := validateMediaURL(u); err == nil {
			t.Errorf("validateMediaURL(%q) = nil, want error", u)
		}
	}
}

func TestParseLoopbackFixtureURLOnlyAcceptsLocalHTTP(t *testing.T) {
	for _, ok := range []string{
		"http://127.0.0.1:18080",
		"http://localhost:18080",
		"http://[::1]:18080",
	} {
		if parseLoopbackFixtureURL(ok) == nil {
			t.Errorf("parseLoopbackFixtureURL(%q) = nil, want parsed URL", ok)
		}
	}
	for _, bad := range []string{
		"",
		"https://127.0.0.1:18080",
		"http://example.com:18080",
		"http://10.0.0.1:18080",
		"http://user@127.0.0.1:18080",
		"http://127.0.0.1.evil.example:18080",
	} {
		if got := parseLoopbackFixtureURL(bad); got != nil {
			t.Errorf("parseLoopbackFixtureURL(%q) = %v, want nil", bad, got)
		}
	}

	// End-to-end check: LAZYTEAMS_FIXTURE_API_URL routes EDU validation strictly to loopback.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Fixture-Original-Host") != "assignments.edu.cloud.microsoft" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer valid-edu" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"value":[]}`)
	}))
	defer srv.Close()

	t.Setenv("LAZYTEAMS_FIXTURE_API_URL", srv.URL)
	goodClient := NewClient(&auth.CredentialSet{EDU: auth.Credential{Token: "valid-edu"}})
	if _, err := goodClient.FetchAssignments(); err != nil {
		t.Fatalf("FetchAssignments with valid fixture token = %v, want nil", err)
	}
	badClient := NewClient(&auth.CredentialSet{EDU: auth.Credential{Token: "bad-edu"}})
	if _, err := badClient.FetchAssignments(); err == nil {
		t.Fatal("FetchAssignments with invalid fixture token succeeded, want 401 error")
	}
}
