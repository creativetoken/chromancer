package verify

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// HuntQuery is how a HuntMail inbox is searched for one account's verification
// mail. To is the envelope recipient to match exactly — the catch-all address
// (e.g. bb@6e.nz) when a platform alias is forwarded into it, or the alias
// itself when mail is delivered straight to the inbox domain. Q, when set,
// narrows by an address that appears in the message's To header (the platform
// alias, e.g. a HackerOne address). FromDomain, when set, keeps only mail with a
// passing DKIM/DMARC for that sender domain (off by default, since an overly
// strict sender filter can drop the real code).
type HuntQuery struct {
	To         string
	Q          string
	FromDomain string
}

func (q HuntQuery) ok() bool { return strings.TrimSpace(q.To) != "" }

// HuntMailProvider reads verification codes/links from a HuntMail catch-all
// inbox over its HTTP API (GET /api/wait), for accounts whose verification mail
// lands there. HuntMail is a self-hosted Cloudflare inbox; unlike IMAPProvider
// it has no IMAP, so this is the email provider for huntmail-backed resources.
// Messages are claimed once (so a re-login does not reuse a consumed code).
type HuntMailProvider struct {
	// Resolve returns the HuntMail query for an account (ok=false when this
	// provider does not serve the account).
	Resolve func(account string) (HuntQuery, bool)
	BaseURL string // e.g. https://huntmail.example.workers.dev (may include a base path)
	APIKey  string // sent as the X-Api-Key header
	Claims  *ClaimStore
	// Gap between long-poll attempts after an empty/transient result. HuntMail's
	// /api/wait already blocks server-side, so a small gap is enough.
	Gap  time.Duration
	HTTP *http.Client
	// OnScan, if set, reports a counts-only diagnostic each poll pass (never any
	// address, subject, code or link), mirroring IMAPProvider.OnScan.
	OnScan func(matched, claimed, extracted int)
	// OnFetchError, if set, reports a transport/HTTP error (otherwise swallowed so
	// polling retries). The text is connection/status, not message content.
	OnFetchError func(err error)
}

// Supports implements Provider: email, when the account resolves to a query.
func (p *HuntMailProvider) Supports(ch Channel, account string) bool {
	if ch != Email || p.Resolve == nil {
		return false
	}
	q, ok := p.Resolve(account)
	return ok && q.ok()
}

// Resend is a no-op (the flow handler clicks resend), matching IMAPProvider.
func (p *HuntMailProvider) Resend(context.Context, Request) error { return nil }

// Unclaim releases a claimed message id so a retry can read the same code again
// (used when a code was fetched but could not be entered). Implements Unclaimer.
func (p *HuntMailProvider) Unclaim(id string) {
	if p.Claims != nil {
		p.Claims.Unclaim(id)
	}
}

func (p *HuntMailProvider) gap() time.Duration {
	if p.Gap <= 0 {
		return 2 * time.Second
	}
	return p.Gap
}

// huntMessage is the subset of HuntMail's message JSON this provider reads.
// Everything here is untrusted mail content and is never surfaced into agent
// instructions — only a code/link is handed back for entry.
type huntMessage struct {
	ID         string   `json:"id"`
	ReceivedAt string   `json:"received_at"`
	Codes      []string `json:"codes"`
	Links      []string `json:"links"`
	Action     *struct {
		URL string `json:"url"`
	} `json:"action"`
	MatchCount int `json:"match_count"`
}

func (m huntMessage) received() (time.Time, bool) {
	if m.ReceivedAt == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, m.ReceivedAt)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// GetCode long-polls HuntMail's /api/wait for a message to the account's
// catch-all matching its alias and newer than Since, returning its code or link.
func (p *HuntMailProvider) GetCode(ctx context.Context, req Request) (Result, error) {
	q, ok := p.Resolve(req.Account)
	if !ok || !q.ok() {
		return Result{}, ErrUnsupported
	}
	client := p.HTTP
	if client == nil {
		client = &http.Client{}
	}
	// HuntMail records mail the instant it arrives; set `since` a little before the
	// trigger so a code that lands between trigger and poll is not missed.
	since := req.Since.Add(-30 * time.Second)
	for {
		if ctx.Err() != nil {
			return Result{}, ErrTimeout
		}
		msg, status, err := p.wait(ctx, client, q, since)
		if err != nil {
			if ctx.Err() != nil {
				return Result{}, ErrTimeout
			}
			if p.OnFetchError != nil {
				p.OnFetchError(err)
			}
			if !sleep(ctx, p.gap()) {
				return Result{}, ErrTimeout
			}
			continue
		}
		if status == http.StatusNoContent || msg == nil {
			// Nothing matched within the server's wait window. It already blocked
			// server-side; a short gap guards against a server that returns 204
			// instantly, and ctx bounds the total.
			if p.OnScan != nil {
				p.OnScan(0, 0, 0)
			}
			if !sleep(ctx, p.gap()) {
				return Result{}, ErrTimeout
			}
			continue
		}
		// A match. If it is already claimed (a stale code from a prior attempt) or
		// carries no code/link, advance `since` past it so the next wait skips it.
		if p.Claims != nil && p.Claims.Claimed(msg.ID) {
			if p.OnScan != nil {
				p.OnScan(1, 1, 0)
			}
			since = advance(since, *msg)
			if !sleep(ctx, p.gap()) {
				return Result{}, ErrTimeout
			}
			continue
		}
		res, extracted := p.extract(req, *msg)
		if !extracted {
			if p.OnScan != nil {
				p.OnScan(1, 0, 0)
			}
			since = advance(since, *msg)
			if !sleep(ctx, p.gap()) {
				return Result{}, ErrTimeout
			}
			continue
		}
		if p.Claims != nil {
			p.Claims.Claim(msg.ID)
		}
		res.MsgID = msg.ID
		if p.OnScan != nil {
			p.OnScan(1, 0, 1)
		}
		return res, nil
	}
}

// extract pulls a code or link from a HuntMail message per the request's
// preference. HuntMail has already parsed codes/links out of the mail, so this
// just picks between them.
func (p *HuntMailProvider) extract(req Request, m huntMessage) (Result, bool) {
	link := ""
	if m.Action != nil {
		link = strings.TrimSpace(m.Action.URL)
	}
	if link == "" && len(m.Links) > 0 {
		link = strings.TrimSpace(m.Links[0])
	}
	if req.WantLink && link != "" {
		return Result{Kind: ResLink, Link: link}, true
	}
	if len(m.Codes) > 0 && strings.TrimSpace(m.Codes[0]) != "" {
		return Result{Kind: ResCode, Code: strings.TrimSpace(m.Codes[0])}, true
	}
	if link != "" {
		return Result{Kind: ResLink, Link: link}, true
	}
	return Result{}, false
}

// wait performs one GET /api/wait. It returns the newest matching message (200),
// or (nil, 204, nil) when nothing matched within the window.
func (p *HuntMailProvider) wait(ctx context.Context, client *http.Client, q HuntQuery, since time.Time) (*huntMessage, int, error) {
	// Bound the server wait by the context deadline, capped at HuntMail's 50s max.
	waitSecs := 50
	if dl, ok := ctx.Deadline(); ok {
		rem := time.Until(dl)
		if rem <= 0 {
			return nil, 0, context.DeadlineExceeded
		}
		if s := int(rem.Seconds()); s < waitSecs {
			if s < 1 {
				s = 1 // still time left; let the server wait up to a second (ctx cancels the request)
			}
			waitSecs = s
		}
	}
	vals := url.Values{}
	vals.Set("to", q.To)
	if q.Q != "" {
		vals.Set("q", q.Q)
	}
	if q.FromDomain != "" {
		vals.Set("from_domain", q.FromDomain)
	}
	vals.Set("since", fmt.Sprintf("%d", since.UnixMilli()))
	vals.Set("timeout", fmt.Sprintf("%d", waitSecs))
	endpoint := strings.TrimRight(p.BaseURL, "/") + "/api/wait?" + vals.Encode()

	reqHTTP, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	reqHTTP.Header.Set("X-Api-Key", p.APIKey)
	reqHTTP.Header.Set("Accept", "application/json")
	// HuntMail asks clients to identify themselves. Use a generic client name only
	// — never the account/user — and never the API key.
	reqHTTP.Header.Set("User-Agent", "chromancer-verify/1.0")

	resp, err := client.Do(reqHTTP)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		io.Copy(io.Discard, resp.Body)
		return nil, resp.StatusCode, nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, resp.StatusCode, fmt.Errorf("huntmail: /api/wait status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var msg huntMessage
	if err := json.NewDecoder(resp.Body).Decode(&msg); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("huntmail: decode /api/wait response: %w", err)
	}
	if msg.ID == "" {
		return nil, http.StatusNoContent, nil
	}
	return &msg, resp.StatusCode, nil
}

// advance moves the poll window to just after a message's received time so the
// next wait does not return the same (stale/unusable) message again. If the
// message has no parseable timestamp, nudge forward by a second to avoid a spin.
func advance(since time.Time, m huntMessage) time.Time {
	if t, ok := m.received(); ok && t.After(since) {
		return t.Add(time.Millisecond)
	}
	return since.Add(time.Second)
}

// sleep waits d or until ctx is done; it returns false if ctx finished first.
func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}
