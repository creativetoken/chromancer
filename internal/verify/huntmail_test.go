package verify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// newHuntServer runs a fake HuntMail /api/wait. handler returns the status and
// body for each call; it also records the last query and headers seen.
type huntServer struct {
	*httptest.Server
	lastQuery  map[string]string
	lastAPIKey string
	lastUA     string
	calls      int32
}

func newHuntServer(t *testing.T, handler func(call int) (status int, body any)) *huntServer {
	t.Helper()
	hs := &huntServer{lastQuery: map[string]string{}}
	hs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/wait" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		n := int(atomic.AddInt32(&hs.calls, 1))
		hs.lastAPIKey = r.Header.Get("X-Api-Key")
		hs.lastUA = r.Header.Get("User-Agent")
		for k := range r.URL.Query() {
			hs.lastQuery[k] = r.URL.Query().Get(k)
		}
		status, body := handler(n)
		if status == http.StatusNoContent || body == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(hs.Close)
	return hs
}

func huntProvider(hs *huntServer, q HuntQuery, claims *ClaimStore) *HuntMailProvider {
	return &HuntMailProvider{
		BaseURL: hs.URL,
		APIKey:  "test-key",
		Claims:  claims,
		Gap:     5 * time.Millisecond,
		Resolve: func(account string) (HuntQuery, bool) { return q, true },
	}
}

func TestHuntMailGetCodeReturnsCode(t *testing.T) {
	hs := newHuntServer(t, func(call int) (int, any) {
		return http.StatusOK, map[string]any{"id": "m1", "received_at": "2026-12-08T10:00:00Z", "codes": []string{"482913"}, "match_count": 1}
	})
	p := huntProvider(hs, HuntQuery{To: "bb@6e.nz", Q: "x+1@wearehackerone.com", FromDomain: "wearehackerone.com"}, NewClaimStore())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res, err := p.GetCode(ctx, Request{Channel: Email, Account: "a", Since: time.Now()})
	if err != nil {
		t.Fatalf("GetCode: %v", err)
	}
	if res.Kind != ResCode || res.Code != "482913" {
		t.Fatalf("got kind=%d code=%q, want ResCode 482913", res.Kind, res.Code)
	}
	if res.MsgID != "m1" {
		t.Fatalf("MsgID=%q, want m1", res.MsgID)
	}
	// Headers and the platform-alias query shape.
	if hs.lastAPIKey != "test-key" {
		t.Errorf("X-Api-Key=%q, want test-key", hs.lastAPIKey)
	}
	if hs.lastUA == "" {
		t.Errorf("User-Agent not set")
	}
	if hs.lastQuery["to"] != "bb@6e.nz" || hs.lastQuery["q"] != "x+1@wearehackerone.com" || hs.lastQuery["from_domain"] != "wearehackerone.com" {
		t.Errorf("query = %+v, want to/q/from_domain set", hs.lastQuery)
	}
	if hs.lastQuery["since"] == "" || hs.lastQuery["timeout"] == "" {
		t.Errorf("since/timeout missing: %+v", hs.lastQuery)
	}
}

func TestHuntMailGetCodePollsPast204(t *testing.T) {
	hs := newHuntServer(t, func(call int) (int, any) {
		if call < 3 {
			return http.StatusNoContent, nil
		}
		return http.StatusOK, map[string]any{"id": "m2", "received_at": "2026-12-08T10:00:00Z", "codes": []string{"112233"}}
	})
	p := huntProvider(hs, HuntQuery{To: "bb@6e.nz", Q: "x@wearehackerone.com"}, NewClaimStore())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res, err := p.GetCode(ctx, Request{Channel: Email, Account: "a", Since: time.Now()})
	if err != nil {
		t.Fatalf("GetCode: %v", err)
	}
	if res.Code != "112233" {
		t.Fatalf("code=%q, want 112233", res.Code)
	}
	if hs.calls < 3 {
		t.Fatalf("calls=%d, expected to poll past the 204s", hs.calls)
	}
}

func TestHuntMailWantLinkPrefersActionURL(t *testing.T) {
	hs := newHuntServer(t, func(call int) (int, any) {
		return http.StatusOK, map[string]any{
			"id":     "m3",
			"codes":  []string{"999999"},
			"links":  []string{"https://x/other"},
			"action": map[string]any{"url": "https://x/verify?t=abc"},
		}
	})
	p := huntProvider(hs, HuntQuery{To: "u@6e.nz"}, NewClaimStore())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res, err := p.GetCode(ctx, Request{Channel: Email, Account: "a", WantLink: true, Since: time.Now()})
	if err != nil {
		t.Fatalf("GetCode: %v", err)
	}
	if res.Kind != ResLink || res.Link != "https://x/verify?t=abc" {
		t.Fatalf("got kind=%d link=%q, want ResLink action url", res.Kind, res.Link)
	}
}

func TestHuntMailClaimedCodeNotReused(t *testing.T) {
	hs := newHuntServer(t, func(call int) (int, any) {
		// Always the same message; it is already claimed, so it must never be returned.
		return http.StatusOK, map[string]any{"id": "dup", "received_at": "2026-12-08T10:00:00Z", "codes": []string{"000000"}}
	})
	claims := NewClaimStore()
	claims.Claim("dup")
	p := huntProvider(hs, HuntQuery{To: "u@6e.nz"}, claims)
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	_, err := p.GetCode(ctx, Request{Channel: Email, Account: "a", Since: time.Now()})
	if err != ErrTimeout {
		t.Fatalf("err=%v, want ErrTimeout (claimed message must not be reused)", err)
	}
}

func TestHuntMailCtxCancelTimesOut(t *testing.T) {
	hs := newHuntServer(t, func(call int) (int, any) { return http.StatusNoContent, nil })
	p := huntProvider(hs, HuntQuery{To: "u@6e.nz"}, NewClaimStore())
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	_, err := p.GetCode(ctx, Request{Channel: Email, Account: "a", Since: time.Now()})
	if err != ErrTimeout {
		t.Fatalf("err=%v, want ErrTimeout", err)
	}
}

func TestHuntMailSupports(t *testing.T) {
	p := &HuntMailProvider{Resolve: func(account string) (HuntQuery, bool) {
		if account == "known" {
			return HuntQuery{To: "u@6e.nz"}, true
		}
		return HuntQuery{}, false
	}}
	if !p.Supports(Email, "known") {
		t.Errorf("Supports(email, known) = false, want true")
	}
	if p.Supports(SMS, "known") {
		t.Errorf("Supports(sms) = true, want false")
	}
	if p.Supports(Email, "unknown") {
		t.Errorf("Supports(email, unknown) = true, want false")
	}
}
