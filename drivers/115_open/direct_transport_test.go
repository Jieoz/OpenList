package _115_open

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	sdk "github.com/OpenListTeam/115-sdk-go"
)

// TEST ONLY. This is the seam for a separately authorized one-shot integration
// harness in this package. Never call Open115.Init or copy a production DB.
// The allowlist is checked before the next transport (network in a live harness).
// The normal driver SDK refresh/persistence mechanism is deliberately unchanged.
type postAllowlistTransport struct {
	next    http.RoundTripper
	blocked int
}

func (t *postAllowlistTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	allowed := (r.URL.String() == sdk.ApiFsGetFiles && r.Method == http.MethodGet) ||
		(r.URL.String() == sdk.ApiFsUploadInit && r.Method == http.MethodPost) ||
		(r.URL.String() == sdk.ApiFsUploadGetToken && r.Method == http.MethodGet)
	// SDK GetFiles carries query parameters. Match the exact endpoint separately.
	u := *r.URL
	u.RawQuery = ""
	if u.String() == sdk.ApiFsGetFiles && r.Method == http.MethodGet {
		allowed = true
	}
	if !allowed {
		t.blocked++
		return nil, errors.New("test transport: endpoint forbidden")
	}
	return t.next.RoundTrip(r)
}
func TestPostAccessOnlyTransportRefusesRefresh(t *testing.T) {
	for _, code := range []int{99, 40100000} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			calls := 0
			transport := &postAllowlistTransport{next: postFixtureTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.String() != sdk.ApiFsUploadInit {
					t.Fatal("forbidden URL reached downstream transport")
				}
				body := fmt.Sprintf(`{"state":false,"code":%d,"message":"fixture expired"}`, code)
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})}
			client := sdk.New(sdk.WithAccessToken("fixture-only-not-a-real-token")).SetHttpClient(&http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("test transport: redirects forbidden") }})
			if _, err := client.UploadInit(context.Background(), &sdk.UploadInitReq{FileName: "fixture", FileSize: 3, Target: "0"}); err == nil {
				t.Fatal("expired access token accepted")
			}
			if calls != 1 || transport.blocked != 1 {
				t.Fatalf("allowlist proof failed: downstream=%d blocked=%d", calls, transport.blocked)
			}
		})
	}
}
