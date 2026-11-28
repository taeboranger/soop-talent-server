package soop

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type audienceTransport func(*http.Request) (*http.Response, error)

func (f audienceTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAudience(t *testing.T) {
	for _, tc := range []struct {
		source, month, path, body string
		bad                       bool
	}{
		{"topfans", "", "/topfans/detail", `[{"userId":"one"},{"userId":"two"},{"userId":"one"}]`, false},
		{"monthly", "202611", "/topfans/monthly?statYm=202611", `{"statYm":"202611","topfans":[{"userId":"one","rank":1}]}`, false},
		{"subscribers", "", "/subscribe-acc/detail", `[]`, false},
		{"monthly", "202611", "/topfans/monthly?statYm=202611", `{"statYm":"202610","topfans":[]}`, true},
		{"monthly", "202611", "/topfans/monthly?statYm=202611", `{"statYm":"202611"}`, true},
		{"subscribers", "", "/subscribe-acc/detail", `{"error":"forbidden"}`, true},
		{"topfans", "", "/topfans/detail", `[{"userNick":"nickname only"}]`, true},
	} {
		t.Run(tc.source+tc.body, func(t *testing.T) {
			c := &Client{HTTP: &http.Client{Transport: audienceTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "api-channel.sooplive.com" || r.URL.RequestURI() != "/v1.1/channel/owner"+tc.path {
					t.Errorf("unexpected URL: %s", r.URL)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}}
			r, err := c.Audience(context.Background(), "owner", tc.source, tc.month)
			if (err != nil) != tc.bad {
				t.Fatalf("%+v %v", r, err)
			}
			if !tc.bad && (r.UserIDs == nil || r.Scope == "") {
				t.Fatalf("missing scope/empty array: %+v", r)
			}
		})
	}
}
